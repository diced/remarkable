package library

import (
	"bytes"
	"context"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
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
	// A legacy relay cannot flag an old projection at the same signed head.
	// Recheck the full catalog once, even if a chunk repair needs a retry.
	if s.All && r.Projection != wire.MCPProjectionVersion {
		r.Rebuild = true
	}
	r.Projection = 0 // GET only. Older relays reject unknown PUT fields.
	var missing map[string]bool
	for {
		if err := prepareMCPRefresh(ctx, o, &r, key, s, preview, missing); err != nil {
			return err
		}
		data, err := json.Marshal(r)
		if err != nil {
			return err
		}
		raw, status, err := request(ctx, &o.Access, o.WriteToken, "PUT", "/chatgpt", data, wire.MaxMCPRepairBytes)
		if err != nil || status == http.StatusNoContent {
			return err
		}
		// A lost derivative can be recovered once, without giving the
		// storage service a way to name a source file or change consent.
		if !s.All || missing != nil || status != http.StatusOK {
			return errors.New("unexpected ChatGPT refresh response")
		}
		missing, err = mcpRepairChunks(raw, r.Keep)
		if err != nil {
			return err
		}
	}
}

func mcpRepairChunks(raw []byte, keep []string) (map[string]bool, error) {
	// Decode indices as pointers so JSON null cannot select position zero.
	var reply struct {
		Missing []*int `json:"missing"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&reply) != nil || decoder.Decode(new(any)) != io.EOF ||
		len(reply.Missing) == 0 || len(reply.Missing) > len(keep) {
		return nil, errSharePermission
	}
	missing := make(map[string]bool, len(reply.Missing))
	for _, i := range reply.Missing {
		if i == nil || *i < 0 || *i >= len(keep) || missing[keep[*i]] {
			return nil, errSharePermission
		}
		missing[keep[*i]] = true
	}
	return missing, nil
}

func prepareMCPRefresh(ctx context.Context, o *vault.Owner, r *wire.MCPRefresh, key []byte, s *wire.MCPSnapshot, preview MCPPreview, missing map[string]bool) error {
	previous := s.Documents
	if r.Rebuild && s.All {
		// Regenerate membership from the signed tablet revision, even at
		// the same head. Retain verified sealed copies only for content
		// independently rediscovered by that fresh scan.
		s.Ready = false
		s.Documents = []wire.MCPDocument{}
	}
	r.Rebuild = false // A response hint, never a privilege sent by the writer.
	if err := refreshMCPCatalog(ctx, o, s, preview); err != nil {
		return err
	}
	if s.All {
		prior := make(map[string][]string)
		for i, d := range previous {
			for _, f := range d.Files {
				if f.Path == d.ID+".ocr" {
					if missing != nil && slices.ContainsFunc(f.Chunks, func(id string) bool { return missing[id] }) {
						previous[i].OCRVersion = "" // Reopen the authenticated OCR record.
					}
					continue
				}
				prior[f.Hash] = f.Chunks
			}
		}
		if err := copyMCPFiles(ctx, o, r, key, s, prior, missing); err != nil {
			return err
		}
		if err := copyMCPOCR(ctx, o, r, key, s, previous); err != nil {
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
	var err error
	r.Snapshot, err = s.Seal(o.Vault, r.Connection, key)
	if err != nil {
		return err
	}
	r.AutoProof, err = mcpAutoProof(o, r)
	return err
}

// Reuse only derivative chunks enumerated by a previously authenticated
// share for the same connection. Never send private backup addresses.
func copyMCPFiles(ctx context.Context, o *vault.Owner, r *wire.MCPRefresh, key []byte, s *wire.MCPSnapshot, prior map[string][]string, missing map[string]bool) error {
	// A notebook usually has one small object per sheet. Read up to one
	// encrypted object batch and overlap two small uploads. Keep large
	// originals on the single-chunk path to bound tablet memory.
	objects := objectBatches{access: &o.Access}
	pending := make([]entry, 0, wire.MaxBatchObjects)
	flush := func() error {
		if err := ctx.Err(); err != nil || len(pending) == 0 {
			return err
		}
		if r.Expires != 0 && r.Expires <= time.Now().Unix() {
			return errSharePermission
		}
		chunks, err := objects.fetch(ctx, pending)
		if err != nil {
			return err
		}
		for pair := range slices.Chunk(pending, 2) {
			err = readTogether(ctx, len(pair), func(ctx context.Context, i int) error {
				return copyMCPFile(ctx, o, r, key, pair[i], nil, nil, chunks)
			})
			if err != nil {
				return err
			}
		}
		pending = pending[:0]
		return nil
	}
	for _, doc := range s.Documents {
		for i, f := range doc.Files {
			old := prior[f.Hash]
			if len(old) != len(f.Chunks) {
				old = nil
			}
			if old != nil && (missing == nil || !slices.ContainsFunc(old, func(id string) bool { return missing[id] })) {
				doc.Files[i].Chunks = old
				continue
			}
			e := entry{Size: f.Size, Hash: f.Hash, Chunks: f.Chunks}
			// The batch reader falls back to a single GET if padding makes
			// a small object too large for the relay's batch endpoint.
			if len(e.Chunks) == 1 && e.Size <= wire.MaxBatchObjectBytes {
				pending = append(pending, e)
				if len(pending) == cap(pending) {
					if err := flush(); err != nil {
						return err
					}
				}
			} else if err := copyMCPFile(ctx, o, r, key, e, old, missing, nil); err != nil {
				return err
			}
			// Duplicates share this slice, including files awaiting a batch.
			// No snapshot can be sealed until every transfer has succeeded.
			prior[f.Hash] = f.Chunks
		}
	}
	return flush()
}

func copyMCPFile(ctx context.Context, o *vault.Owner, r *wire.MCPRefresh, key []byte, f entry, old []string, missing map[string]bool, batch map[string][]byte) error {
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
		plain, err := readChunk(ctx, &o.Access, o.Key, id, n, batch)
		if err != nil {
			return err
		}
		sum.Write(plain)
		remaining -= int64(n)
		// Verify the complete original, but upload only missing parts.
		if old != nil && !missing[old[j]] {
			clear(plain)
			f.Chunks[j] = old[j]
			continue
		}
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
	return nil
}

func putMCPChunk(ctx context.Context, o *vault.Owner, r *wire.MCPRefresh, sealed []byte) (string, error) {
	if r.Expires != 0 && r.Expires <= time.Now().Unix() {
		return "", errSharePermission
	}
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
