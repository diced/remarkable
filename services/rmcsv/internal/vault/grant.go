package vault

import (
	"rmcsv/internal/wire"

	"bytes"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/hpke"
	"encoding/hex"
	"encoding/json"
	"errors"
)

// Reader's HPKE private key is generated locally. Access is nil until the tablet approves it.
type Reader struct {
	*Access
	PrivateKey []byte `json:"readerPrivateKey"`
}

func NewReader() (*Reader, error) {
	private, err := hpke.DHKEM(ecdh.X25519()).GenerateKey()
	if err != nil {
		return nil, err
	}
	seed, err := private.Bytes()
	if err != nil {
		return nil, err
	}
	return &Reader{PrivateKey: seed}, nil
}

func (r *Reader) PublicKey() (string, error) {
	if r == nil {
		return "", errors.New("missing reader identity")
	}
	k, err := hpke.DHKEM(ecdh.X25519()).NewPrivateKey(r.PrivateKey)
	if err != nil {
		return "", errors.New("invalid reader private key")
	}
	return hex.EncodeToString(k.PublicKey().Bytes()), nil
}

func (r *Reader) Validate() error {
	if _, err := r.PublicKey(); err != nil {
		return err
	}
	if r.Access != nil {
		if r.Checkpoint == nil {
			return errors.New("enrolled reader has no signed checkpoint")
		}
		return r.Access.Validate()
	}
	return nil
}

type Grant = wire.Grant

// ErrPendingGrant asks an online reader to prove its previous approval descends
// from its local checkpoint before replacing that approval with a newer one.
var ErrPendingGrant = errors.New("verify the previous grant checkpoint before accepting another grant")

// Grant expects the operator to verify readerPublic with the reader out of band.
func (o *Owner) Grant(readerPublic string) (*Grant, error) {
	if err := o.Validate(); err != nil {
		return nil, err
	}
	if o.Checkpoint == nil || o.Checkpoint.Sequence <= o.RotatedAt {
		return nil, errors.New("publish and verify a revision with the active key before granting access")
	}
	raw, err := wire.DecodeID(readerPublic)
	if err != nil {
		return nil, err
	}
	pub, err := hpke.DHKEM(ecdh.X25519()).NewPublicKey(raw)
	if err != nil {
		return nil, err
	}
	info := o.Access
	info.PreviousKeys = nil
	info.GrantFloor = nil
	body, err := json.Marshal(info)
	if err != nil {
		return nil, err
	}
	defer clear(body)
	g := &Grant{Vault: o.Vault, Recipient: readerPublic}
	g.Ciphertext, err = hpke.Seal(pub, hpke.HKDFSHA256(), hpke.AES256GCM(), g.Context(), body)
	if err != nil {
		return nil, err
	}
	g.Signature = ed25519.Sign(ed25519.NewKeyFromSeed(o.SigningSeed), g.SigningBytes())
	return g, nil
}

// Accept pins the complete tablet public key independently supplied by the owner.
func (r *Reader) Accept(g *Grant, pinnedVault string) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if err := g.Validate(); err != nil {
		return err
	}
	recipient, err := r.PublicKey()
	if err != nil {
		return err
	}
	if pinnedVault != g.Vault || recipient != g.Recipient {
		return errors.New("enrollment does not match the pinned tablet and this reader")
	}
	priv, err := hpke.DHKEM(ecdh.X25519()).NewPrivateKey(r.PrivateKey)
	if err != nil {
		return err
	}
	body, err := hpke.Open(priv, hpke.HKDFSHA256(), hpke.AES256GCM(), g.Context(), g.Ciphertext)
	if err != nil {
		return errors.New("unable to decrypt reader enrollment")
	}
	defer clear(body)
	var updated Access
	if err = json.Unmarshal(body, &updated); err != nil {
		return errors.New("invalid enrollment data")
	}
	if err = updated.Validate(); err != nil {
		return err
	}
	if updated.Vault != pinnedVault || updated.Checkpoint == nil || updated.GrantFloor != nil || len(updated.PreviousKeys) != 0 {
		return errors.New("invalid enrollment checkpoint or role")
	}
	if r.Access != nil {
		if r.Vault != updated.Vault || updated.Epoch < r.Epoch || updated.Checkpoint.Sequence < r.Checkpoint.Sequence {
			return errors.New("refusing replacement identity or stale enrollment")
		}
		if updated.Checkpoint.Sequence == r.Checkpoint.Sequence && updated.Checkpoint.ID() != r.Checkpoint.ID() {
			return errors.New("enrollment contains a conflicting checkpoint")
		}
		if updated.Epoch == r.Epoch && !bytes.Equal(updated.Key, r.Key) {
			return errors.New("conflicting key for enrolled epoch")
		}
		if floor := r.GrantFloor; floor != nil && floor.Sequence > r.Checkpoint.Sequence && floor.ID() != updated.Checkpoint.ID() {
			if updated.Checkpoint.Sequence <= floor.Sequence {
				return errors.New("refusing a stale or conflicting grant checkpoint")
			}
			return ErrPendingGrant
		}
		updated.PreviousKeys = r.PreviousKeys
		if updated.Epoch > r.Epoch {
			if updated.PreviousKeys == nil {
				updated.PreviousKeys = make(map[uint64][]byte)
			}
			updated.PreviousKeys[r.Epoch] = r.Key
		}
		// Keep the earlier checkpoint so the sync client's normal chain walk still
		// proves continuity from the reader's own independently stored history.
		if updated.Checkpoint.Sequence > r.Checkpoint.Sequence {
			updated.GrantFloor = updated.Checkpoint
		}
		updated.Checkpoint = r.Checkpoint
	}
	r.Access = &updated
	return nil
}
