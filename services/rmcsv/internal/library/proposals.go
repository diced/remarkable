package library

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

func PendingProposals(ctx context.Context, o *vault.Owner) ([]string, error) {
	b, _, err := request(ctx, &o.Access, o.WriteToken, "GET", "/proposals", nil, 8192)
	if err != nil {
		return nil, err
	}
	var ids []string
	if json.Unmarshal(b, &ids) != nil || ids == nil || len(ids) > 32 {
		return nil, errors.New("invalid pending proposal list")
	}
	for _, id := range ids {
		if _, err := wire.DecodeID(id); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

type ProposalStatus struct {
	ID       string `json:"id"`
	Conflict bool   `json:"conflict"`
}

var ErrInvalidProposal = errors.New("invalid or stale encrypted website change")

func ProposalIndex(ctx context.Context, o *vault.Owner) ([]ProposalStatus, error) {
	b, _, err := request(ctx, &o.Access, o.WriteToken, "GET", "/proposals/index", nil, 512<<10)
	if err != nil {
		return nil, err
	}
	var list []ProposalStatus
	if json.Unmarshal(b, &list) != nil || list == nil || len(list) > 32 {
		return nil, errors.New("invalid website change index")
	}
	seen := make(map[string]bool)
	for _, item := range list {
		if !wire.ValidID(item.ID) || seen[item.ID] {
			return nil, errors.New("invalid website change identifier")
		}
		seen[item.ID] = true
	}
	return list, nil
}

func ConflictProposal(ctx context.Context, o *vault.Owner, id string) error {
	if !wire.ValidID(id) {
		return ErrInvalidProposal
	}
	_, _, err := request(ctx, &o.Access, o.WriteToken, "PUT", "/proposals/"+id+"/conflict", nil, 1024)
	return err
}

// ReadProposal returns private plaintext only to the writer. The caller clears the
// returned buffer. The store never receives this key or the proposal header.
func ReadProposal(ctx context.Context, o *vault.Owner, id string) ([]byte, error) {
	if _, err := wire.DecodeID(id); err != nil {
		return nil, err
	}
	b, _, err := request(ctx, &o.Access, o.WriteToken, "GET", "/proposals/"+id, nil, wire.MaxProposalSize)
	if err != nil {
		return nil, err
	}
	if len(b) < wire.MinProposalSize {
		return nil, fmt.Errorf("%w: short encrypted proposal", ErrInvalidProposal)
	}
	if box, ok := bytes.CutPrefix(b, []byte(wire.MCPPrefix)); ok {
		return openMCPChange(o, id, box)
	}
	key, err := hkdf.Key(sha256.New, o.Key, b[:32], "rmcsv/v2/proposal", 32)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	payload := b[44:]
	plain, err := g.Open(payload[:0], b[32:44], payload, []byte("rmcsv/v2/proposal\x00"+o.Vault+"\x00"+id))
	if err != nil {
		return nil, fmt.Errorf("%w: proposal did not open with the current vault key", ErrInvalidProposal)
	}
	return plain, nil
}

func RetireProposal(ctx context.Context, o *vault.Owner, id string) error {
	if _, err := wire.DecodeID(id); err != nil {
		return err
	}
	_, _, err := request(ctx, &o.Access, o.WriteToken, "DELETE", "/proposals/"+id, nil, 1024)
	return err
}

// ProposalBaseline checks both the writer's pin and the current relay head before
// exposing verified native metadata hashes to the tablet conflict check.
func ProposalBaseline(ctx context.Context, o *vault.Owner, base, folder string) (map[string]string, string, error) {
	m, err := proposalManifest(ctx, o, base)
	if err != nil {
		return nil, "", err
	}
	if len(m.Entries) == 0 {
		return nil, "", ErrInvalidProposal
	}
	parent := ""
	if folder != "" {
		docs, err := m.catalog(ctx, &o.Access)
		if err != nil {
			return nil, "", err
		}
		parent, err = uploadParent(docs, folder)
		if err != nil {
			return nil, "", ErrInvalidProposal
		}
	}
	hashes := make(map[string]string)
	for _, entry := range m.Entries {
		if !entry.Dir && !strings.Contains(entry.Path, "/") && strings.HasSuffix(entry.Path, ".metadata") {
			hashes[entry.Path] = entry.Hash
		}
	}
	return hashes, parent, nil
}

func proposalManifest(ctx context.Context, o *vault.Owner, base string) (*manifest, error) {
	signature, err := base64.StdEncoding.DecodeString(base)
	if o.Checkpoint == nil || err != nil || len(signature) != ed25519.SignatureSize {
		return nil, fmt.Errorf("%w: invalid or missing signed proposal base", ErrInvalidProposal)
	}
	if err := CheckPublishCheckpoint(ctx, o); err != nil {
		return nil, err
	}
	// Traverse from the local pin; independent valid signatures do not prove
	// membership in the tablet's accepted history. Bound work per approval.
	parent := o.Checkpoint
	if !bytes.Equal(signature, parent.Signature) {
		oldest := parent.Sequence - min(parent.Sequence-1, uint64(128))
		for prior, err := range ancestors(ctx, &o.Access, parent, oldest, 1) {
			if err != nil {
				return nil, err
			}
			parent = prior
			if bytes.Equal(signature, parent.Signature) {
				break
			}
		}
		if !bytes.Equal(signature, parent.Signature) {
			return nil, fmt.Errorf("%w: proposal base is outside the recent signed history; resubmit from the current backup", ErrInvalidProposal)
		}
	}

	m, err := loadManifest(ctx, &o.Access, parent)
	if err != nil {
		return nil, err
	}
	if m.Epoch != o.Epoch {
		return nil, fmt.Errorf("%w: proposal predates the current encryption period", ErrInvalidProposal)
	}
	return m, nil
}
