package vault

import (
	"rmcsv/internal/wire"

	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"net"
	"net/url"
	"strings"
)

type Access struct {
	URL          string            `json:"url"`
	Vault        string            `json:"vault"`
	ReadToken    string            `json:"readToken"`
	Key          []byte            `json:"key"`
	Epoch        uint64            `json:"epoch"`
	PreviousKeys map[uint64][]byte `json:"previousKeys,omitempty"`
	Checkpoint   *Head             `json:"checkpoint,omitempty"`
	GrantFloor   *Head             `json:"grantFloor,omitempty"`
}

// SigningSeed never travels in a grant. Checkpoint must be saved after a verified commit.
type Owner struct {
	Access
	ReaderSite  string `json:"readerSite,omitempty"`
	Username    string `json:"username,omitempty"`
	WriteToken  string `json:"writeToken"`
	SigningSeed []byte `json:"signingSeed"`
	RotatedAt   uint64 `json:"rotatedAt,omitempty"`
}

func NewOwner(relayURL string) (*Owner, error) {
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		return nil, err
	}
	o := &Owner{
		Access:     Access{URL: strings.TrimRight(relayURL, "/"), Vault: hex.EncodeToString(public), ReadToken: hex.EncodeToString(randomBytes(32)), Key: randomBytes(32), Epoch: 1},
		WriteToken: hex.EncodeToString(randomBytes(32)), SigningSeed: private.Seed(),
	}
	return o, o.Validate()
}

// ParseServiceURL validates the saved reader or storage address without changing the URL bound into grants.
func ParseServiceURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, `?#\`) {
		return nil, errors.New("invalid service URL")
	}
	host := u.Hostname()
	if u.Scheme != "https" && !(u.Scheme == "http" && (strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback())) {
		return nil, errors.New("use HTTPS outside localhost or numeric loopback")
	}
	return u, nil
}

func (a *Access) Validate() error {
	if a == nil || len(a.Key) != 32 || a.Epoch == 0 {
		return errors.New("invalid vault access")
	}
	if _, err := ParseServiceURL(a.URL); err != nil {
		return err
	}
	if _, err := wire.DecodeID(a.Vault); err != nil {
		return errors.New("invalid vault identity")
	}
	if _, err := wire.DecodeID(a.ReadToken); err != nil {
		return errors.New("invalid read credential")
	}
	for epoch, key := range a.PreviousKeys {
		if epoch == 0 || epoch >= a.Epoch || len(key) != 32 {
			return errors.New("invalid archived key")
		}
	}
	if a.Checkpoint != nil && (a.Checkpoint.Vault != a.Vault || a.Checkpoint.Verify() != nil) {
		return errors.New("invalid saved checkpoint")
	}
	if floor := a.GrantFloor; floor != nil {
		if a.Checkpoint == nil || floor.Vault != a.Vault || floor.Verify() != nil ||
			(floor.Sequence == a.Checkpoint.Sequence && floor.ID() != a.Checkpoint.ID()) {
			return errors.New("invalid grant checkpoint")
		}
	}
	return nil
}

func (o *Owner) Validate() error {
	if o == nil || len(o.SigningSeed) != ed25519.SeedSize {
		return errors.New("invalid owner identity")
	}
	if err := o.Access.Validate(); err != nil {
		return err
	}
	if _, err := wire.DecodeID(o.WriteToken); err != nil || o.WriteToken == o.ReadToken {
		return errors.New("invalid writer credential")
	}
	pub := ed25519.NewKeyFromSeed(o.SigningSeed).Public().(ed25519.PublicKey)
	if hex.EncodeToString(pub) != o.Vault {
		return errors.New("writer identity mismatch")
	}
	if o.RotatedAt != 0 && (o.Checkpoint == nil || o.RotatedAt > o.Checkpoint.Sequence) {
		return errors.New("invalid rotation marker")
	}
	return nil
}

func (o *Owner) Rotate() error {
	if err := o.Validate(); err != nil {
		return err
	}
	if o.Checkpoint == nil || o.Checkpoint.Sequence <= o.RotatedAt {
		return errors.New("publish the current epoch before rotating")
	}
	if o.Epoch == ^uint64(0) {
		return errors.New("epochs exhausted")
	}
	if o.PreviousKeys == nil {
		o.PreviousKeys = make(map[uint64][]byte)
	}
	o.PreviousKeys[o.Epoch] = o.Key
	o.Epoch++
	o.Key = randomBytes(32)
	o.RotatedAt = o.Checkpoint.Sequence
	return nil
}
