// Package library publishes and restores encrypted, tablet-signed snapshots.
package library

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"strconv"
	"strings"
	"time"

	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

var httpClient = &http.Client{
	Timeout:       2 * time.Minute,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func digest(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func validID(s string) bool {
	if len(s) != 64 || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func request(ctx context.Context, a *vault.Access, token, method, suffix string, data []byte, limit int64) ([]byte, int, error) {
	res, status, err := relayResponse(ctx, a, token, method, suffix, data, limit)
	if err != nil {
		return nil, status, err
	}
	defer res.Body.Close()
	// The relay sets Content-Length on ciphertext. Read straight into the final
	// slice instead of growing and copying a buffer for every chunk.
	if res.ContentLength >= 0 {
		body := make([]byte, res.ContentLength)
		if _, err := io.ReadFull(res.Body, body); err != nil {
			return nil, status, err
		}
		// Read through EOF so late framing errors are reported as well.
		var extra [1]byte
		if _, err := io.ReadFull(res.Body, extra[:]); err != io.EOF {
			if err == nil {
				err = errors.New("relay response exceeded its declared length")
			}
			return nil, status, err
		}
		return body, status, nil
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if int64(len(body)) > limit {
		return nil, status, errors.New("oversized relay response")
	}
	return body, status, err
}

// The caller owns the response body on success and enforces the streaming limit.
func relayResponse(ctx context.Context, a *vault.Access, token, method, suffix string, data []byte, limit int64) (*http.Response, int, error) {
	if !validID(a.Vault) {
		return nil, 0, errors.New("invalid vault ID")
	}
	u, err := vault.ParseServiceURL(a.URL)
	if err != nil {
		return nil, 0, err
	}
	endpoint := strings.TrimRight(u.String(), "/") + "/v2/vaults/" + a.Vault + suffix
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(data))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept-Encoding", "identity")
	if method == "PUT" {
		kind := "application/json"
		if strings.HasPrefix(suffix, "/objects/") || suffix == "/screen" {
			kind = "application/octet-stream"
		}
		req.Header.Set("Content-Type", kind)
	}
	res, err := httpClient.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("relay unreachable: %w", err)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		res.Body.Close()
		return nil, res.StatusCode, fmt.Errorf("relay returned HTTP %d", res.StatusCode)
	}
	if res.ContentLength > limit {
		res.Body.Close()
		return nil, res.StatusCode, errors.New("oversized relay response")
	}
	return res, res.StatusCode, nil
}

// CheckRegistration is for a saved writer that does not have its first checkpoint
// yet. A signed pending publication must be resumed before making this probe.
func CheckRegistration(ctx context.Context, o *vault.Owner) (bool, error) {
	_, status, err := request(ctx, &o.Access, o.WriteToken, "GET", "/head", nil, 8192)
	switch status {
	case http.StatusUnauthorized:
		return false, nil
	case http.StatusNotFound:
		return true, nil
	case http.StatusOK:
		return false, errors.New("relay already has a revision without a matching local checkpoint; check the writer recovery kit")
	default:
		if err == nil {
			err = errors.New("unexpected relay registration response")
		}
		return false, err
	}
}

func Register(ctx context.Context, o *vault.Owner, provision string) error {
	body, err := json.Marshal(map[string]string{"read_hash": digest([]byte(o.ReadToken)), "write_hash": digest([]byte(o.WriteToken))})
	if err != nil {
		return err
	}
	_, _, err = request(ctx, &o.Access, provision, "PUT", "", body, 4096)
	return err
}

func getHead(ctx context.Context, a *vault.Access, sequence uint64) (*vault.Head, error) {
	suffix := "/head"
	if sequence != 0 {
		suffix = "/revisions/" + strconv.FormatUint(sequence, 10)
	}
	b, status, err := request(ctx, a, a.ReadToken, "GET", suffix, nil, 8192)
	if status == 404 && sequence == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var h vault.Head
	if err = json.Unmarshal(b, &h); err != nil || h.Vault != a.Vault || h.Sequence == 0 || (sequence != 0 && h.Sequence != sequence) || h.Verify() != nil {
		return nil, errors.New("invalid signed relay revision")
	}
	return &h, nil
}

// ancestors yields verified parents, newest first. The known child anchors each
// signature to this history. Short lookups can start small and stop immediately.
func ancestors(ctx context.Context, a *vault.Access, tip *vault.Head, oldest uint64, initialWindow int) iter.Seq2[*vault.Head, error] {
	return func(yield func(*vault.Head, error) bool) {
		child, window := tip, initialWindow
		rangeReads := true
		for child.Sequence > oldest {
			last := child.Sequence - 1
			count := min(uint64(window), child.Sequence-oldest)
			var heads []vault.Head
			if rangeReads && count > 1 {
				first := child.Sequence - count
				path := fmt.Sprintf("/revisions/%d-%d", first, last)
				raw, status, err := request(ctx, a, a.ReadToken, "GET", path, nil, int64(count)*8192)
				switch {
				case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
					rangeReads = false
				case err != nil:
					yield(nil, err)
					return
				default:
					if json.Unmarshal(raw, &heads) != nil || len(heads) != int(count) {
						yield(nil, errors.New("incomplete signed revision range"))
						return
					}
				}
			}
			if len(heads) == 0 {
				head, err := getHead(ctx, a, last)
				if err != nil {
					yield(nil, err)
					return
				}
				heads = []vault.Head{*head}
			}
			for i := len(heads) - 1; i >= 0; i-- {
				head := &heads[i]
				if err := ctx.Err(); err != nil {
					yield(nil, err)
					return
				}
				// Single GETs have already verified the signature in getHead.
				if len(heads) > 1 && head.Verify() != nil {
					yield(nil, errors.New("invalid signed relay revision"))
					return
				}
				if head.Sequence != child.Sequence-1 || head.Vault != a.Vault || head.ID() != child.Parent {
					yield(nil, errors.New("broken signed revision chain"))
					return
				}
				child = head
				if !yield(head, nil) {
					return
				}
			}
			window = min(wire.MaxBatchRevisions, window*4)
		}
	}
}

func getObject(ctx context.Context, a *vault.Access, id string, limit int) ([]byte, error) {
	if !validID(id) {
		return nil, errors.New("invalid encrypted object address")
	}
	b, _, err := request(ctx, a, a.ReadToken, "GET", "/objects/"+id, nil, int64(limit))
	if err == nil && digest(b) != id {
		err = errors.New("encrypted object checksum mismatch")
	}
	return b, err
}

// An older relay can serve the same signed manifest through individual GETs.
func descriptorBatch(ctx context.Context, a *vault.Access, entries map[string]entry, names []string) (map[string][]byte, bool, error) {
	sizes := make(map[string]int)
	var ids []string
	total := 0
	for _, name := range names {
		e := entries[name]
		if len(e.Chunks) != 1 || e.Size <= 0 || e.Size > wire.MaxBatchObjectBytes {
			continue
		}
		id, size := e.Chunks[0], vault.CiphertextSize(int(e.Size))
		if size > wire.MaxBatchObjectBytes || sizes[id] != 0 {
			continue
		}
		ids = append(ids, id)
		sizes[id] = size
		total += size
	}
	if len(ids) < 2 {
		return nil, true, nil
	}
	if len(ids) > wire.MaxBatchObjects {
		return nil, false, errors.New("too many descriptors in batch")
	}
	raw, status, err := request(ctx, a, a.ReadToken, "GET", "/object-batch/"+strings.Join(ids, ","), nil, int64(total))
	if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if len(raw) != total {
		return nil, false, errors.New("incorrect ciphertext batch length")
	}
	result := make(map[string][]byte, len(ids))
	for _, id := range ids {
		n := sizes[id]
		b := raw[:n:n]
		if digest(b) != id {
			return nil, false, errors.New("encrypted object checksum mismatch")
		}
		result[id], raw = b, raw[n:]
	}
	return result, true, nil
}

// Publication only needs proof of the stored ciphertext digest. Hash the read-back
// in one pass without retaining another copy of the object on the tablet.
func verifyObject(ctx context.Context, a *vault.Access, id string) error {
	if !validID(id) {
		return errors.New("invalid encrypted object address")
	}
	res, _, err := relayResponse(ctx, a, a.ReadToken, "GET", "/objects/"+id, nil, vault.MaxCiphertext)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(res.Body, vault.MaxCiphertext+1))
	if err != nil {
		return err
	}
	if n > vault.MaxCiphertext {
		return errors.New("oversized relay response")
	}
	if hex.EncodeToString(hash.Sum(nil)) != id {
		return errors.New("encrypted object checksum mismatch")
	}
	return nil
}

func putVerified(ctx context.Context, o *vault.Owner, kind string, plaintext []byte) (string, error) {
	b, err := vault.Seal(o.Key, kind, plaintext)
	if err != nil {
		return "", err
	}
	id := digest(b)
	if _, _, err = request(ctx, &o.Access, o.WriteToken, "PUT", "/objects/"+id, b, 4096); err != nil {
		return "", err
	}
	// Read back the exact ciphertext before a signed head can reference it.
	return id, verifyObject(ctx, &o.Access, id)
}

func verifiedTip(ctx context.Context, a *vault.Access) (*vault.Head, error) {
	return verifiedHead(ctx, a, 0)
}

// A nonzero sequence selects a revision newer than the pin. Authenticate the
// entire chain down to the pin even after finding the requested revision.
func verifiedHead(ctx context.Context, a *vault.Access, sequence uint64) (*vault.Head, error) {
	tip, err := getHead(ctx, a, 0)
	if err != nil {
		return nil, err
	}
	if tip == nil {
		return nil, errors.New("relay is empty; holding the local checkpoint")
	}
	pin := a.Checkpoint
	if pin == nil || pin.Vault != a.Vault || pin.Verify() != nil {
		return nil, errors.New("a trusted enrollment checkpoint is required")
	}
	if tip.Sequence < pin.Sequence {
		return nil, errors.New("relay has rolled back")
	}
	floor := a.GrantFloor
	if floor != nil && tip.Sequence < floor.Sequence {
		return nil, errors.New("relay is behind the trusted enrollment revision")
	}
	if sequence != 0 && (sequence <= pin.Sequence || sequence > tip.Sequence) {
		return nil, errors.New("requested revision lies outside the verified range")
	}
	if floor != nil && ((floor.Sequence == pin.Sequence && floor.ID() != pin.ID()) ||
		(floor.Sequence == tip.Sequence && floor.ID() != tip.ID())) {
		return nil, errors.New("relay diverges from enrollment revision")
	}
	if tip.Sequence == pin.Sequence {
		if tip.ID() != pin.ID() {
			return nil, errors.New("revision diverges from local checkpoint")
		}
		return tip, nil
	}
	selected, cursor := tip, tip
	for prior, err := range ancestors(ctx, a, tip, pin.Sequence+1, wire.MaxBatchRevisions) {
		if err != nil {
			return nil, err
		}
		if floor != nil && prior.Sequence == floor.Sequence && prior.ID() != floor.ID() {
			return nil, errors.New("relay diverges from enrollment revision")
		}
		if prior.Sequence == sequence {
			selected = prior
		}
		cursor = prior
	}
	if cursor.Parent != pin.ID() {
		return nil, errors.New("revision diverges from local checkpoint")
	}
	return selected, nil
}
