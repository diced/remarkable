package library

import (
	"context"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

var errSharePermission = errors.New("invalid or expired ChatGPT refresh permission")

func mcpKey(o *vault.Owner, r *wire.MCPRefresh, purpose string) ([]byte, error) {
	if (r.Mode != "catalog" && r.Mode != "organize") || !wire.ValidID(r.Connection) ||
		(r.Expires != 0 && r.Expires <= time.Now().Unix()) || r.Expires > 1<<53-1 {
		return nil, errSharePermission
	}
	return hkdf.Key(sha256.New, o.Key, []byte(o.Vault), "rmcsv/v2/chatgpt/"+purpose+r.Mode+"/"+r.Connection+"/"+strconv.FormatInt(r.Expires, 10), 32)
}

// The browser and tablet alone can grant this permission. Even a valid
// OAuth token (which opens the share) cannot enable auto updates, change
// the selection, switch the sharing mode or extend its lifetime.
func mcpAutoProof(o *vault.Owner, r *wire.MCPRefresh) (string, error) {
	key, err := mcpKey(o, r, "auto/")
	if err != nil {
		return "", err
	}
	defer clear(key)
	mac := hmac.New(sha256.New, key)
	mac.Write(r.Snapshot)
	return hex.EncodeToString(mac.Sum(nil)), nil
}

// RefreshMCP runs off the sync path. It never commits a head, updates the
// owner's checkpoint or gives the relay a vault key.
func RefreshMCP(ctx context.Context, o *vault.Owner, preview MCPPreview) error {
	if o.Checkpoint == nil || o.Checkpoint.Vault != o.Vault || o.Checkpoint.Verify() != nil {
		return errSharePermission
	}
	raw, status, err := request(ctx, &o.Access, o.WriteToken, "GET", "/chatgpt", nil, wire.MaxMCPShareRequest)
	if status == http.StatusNotFound || status == http.StatusNoContent {
		return nil
	} // older or disabled service
	if err != nil {
		return err
	}
	var r wire.MCPRefresh
	if status != http.StatusOK || json.Unmarshal(raw, &r) != nil || r.Head != o.Checkpoint.ID() || !wire.ValidID(r.SnapshotID) {
		return errSharePermission
	}
	proof, err := mcpAutoProof(o, &r)
	if err != nil || !hmac.Equal([]byte(proof), []byte(r.AutoProof)) {
		return errSharePermission
	}
	key, err := mcpKey(o, &r, "")
	if err != nil {
		return err
	}
	defer clear(key)
	s, err := wire.OpenMCPSnapshot(o.Vault, r.Connection, key, r.Snapshot)
	if err != nil {
		return err
	}
	defer s.ClearPages()
	if s.All != r.All {
		return errSharePermission
	}
	prior := make(map[string][]string)
	previous := s.Documents
	for _, d := range s.Documents {
		for _, f := range d.Files {
			prior[f.Hash] = f.Chunks
		}
	}
	if err = refreshMCPCatalog(ctx, o, s, preview); err != nil {
		return err
	}
	if s.All {
		if err = copyMCPFiles(ctx, o, &r, key, s, prior); err != nil {
			return err
		}
		if err = copyMCPOCR(ctx, o, &r, key, s, previous); err != nil {
			return err
		}
		seen := make(map[string]bool)
		r.Keep = nil
		for _, doc := range s.Documents {
			for _, f := range doc.Files {
				for _, id := range f.Chunks {
					if !seen[id] {
						seen[id] = true
						r.Keep = append(r.Keep, id)
					}
				}
			}
		}
	}
	r.Snapshot, err = s.Seal(o.Vault, r.Connection, key)
	if err != nil {
		return err
	}
	r.AutoProof, err = mcpAutoProof(o, &r)
	if err != nil {
		return err
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, status, err = request(ctx, &o.Access, o.WriteToken, "PUT", "/chatgpt", data, 4096)
	if err == nil && status != http.StatusNoContent {
		return errors.New("unexpected ChatGPT refresh response")
	}
	return err
}

// Reuse only derivative chunks enumerated by a previously authenticated
// share for the same connection. Never send private backup addresses.
func copyMCPFiles(ctx context.Context, o *vault.Owner, r *wire.MCPRefresh, key []byte, s *wire.MCPSnapshot, prior map[string][]string) error {
	for _, doc := range s.Documents {
		for i, f := range doc.Files {
			if chunks, ok := prior[f.Hash]; ok && len(chunks) == len(f.Chunks) {
				doc.Files[i].Chunks = chunks
				continue
			}
			box, aad, err := wire.MCPFileBox(o.Vault, r.Connection, key, f.Hash)
			if err != nil {
				return err
			}
			sum := sha256.New()
			remaining := f.Size
			for j, id := range f.Chunks {
				if r.Expires != 0 && r.Expires <= time.Now().Unix() {
					return errSharePermission
				}
				n := int(min(int64(chunkSize), remaining))
				plain, err := readChunk(ctx, &o.Access, o.Key, id, n, nil)
				if err != nil {
					return err
				}
				sum.Write(plain)
				remaining -= int64(n)
				sealed := box.Seal(nil, nil, plain, aad)
				clear(plain)
				address, err := putMCPChunk(ctx, o, r, sealed)
				if err != nil {
					return err
				}
				f.Chunks[j] = address
			}
			if remaining != 0 || hex.EncodeToString(sum.Sum(nil)) != f.Hash {
				return errFileChecksum
			}
			prior[f.Hash] = f.Chunks
		}
	}
	return nil
}

func putMCPChunk(ctx context.Context, o *vault.Owner, r *wire.MCPRefresh, sealed []byte) (string, error) {
	address := digest(sealed)
	_, status, err := request(ctx, &o.Access, o.WriteToken, "PUT", "/chatgpt/"+r.Connection+"/"+address, sealed, 4096)
	if err != nil {
		return "", err
	}
	if status != http.StatusNoContent {
		return "", errors.New("unexpected ChatGPT file response")
	}
	return address, nil
}
