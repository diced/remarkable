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
		return nil, errors.New("short encrypted proposal")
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
		return nil, errors.New("proposal did not open with the current vault key")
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
func ProposalBaseline(ctx context.Context, o *vault.Owner, base string) (map[string]string, error) {
	signature, err := base64.StdEncoding.DecodeString(base)
	if o.Checkpoint == nil || err != nil || len(signature) != ed25519.SignatureSize {
		return nil, errors.New("invalid or missing signed proposal base")
	}
	if err := CheckPublishCheckpoint(ctx, o); err != nil {
		return nil, err
	}
	// Traverse from the local pin; independent valid signatures do not prove
	// membership in the tablet's accepted history. Bound work per approval.
	parent := o.Checkpoint
	for depth := 0; !bytes.Equal(signature, parent.Signature); depth++ {
		if depth == 128 || parent.Sequence <= 1 {
			return nil, errors.New("proposal base is outside the recent signed history; resubmit from the current backup")
		}
		previous, err := getHead(ctx, &o.Access, parent.Sequence-1)
		if err != nil {
			return nil, err
		}
		if previous == nil || previous.ID() != parent.Parent {
			return nil, errors.New("signed proposal history diverges from the writer checkpoint")
		}
		parent = previous
	}
	m, err := loadManifest(ctx, &o.Access, parent)
	if err != nil {
		return nil, err
	}
	if m.Epoch != o.Epoch {
		return nil, errors.New("publish the new encryption period before applying changes")
	}
	hashes := make(map[string]string)
	for _, entry := range m.Entries {
		if !entry.Dir && !strings.Contains(entry.Path, "/") && strings.HasSuffix(entry.Path, ".metadata") {
			hashes[entry.Path] = entry.Hash
		}
	}
	return hashes, nil
}
