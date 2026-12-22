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
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

// Allow an 18s Wi-Fi dial and leave room for confirmation before the
// native sync worker gives up at 30s. File transfers keep the longer limit.
const headTimeout = 24 * time.Second

var httpClient = &http.Client{
	Transport:     newRelayTransport(),
	Timeout:       2 * time.Minute,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func digest(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

type relayHTTPError struct {
	status  int
	retryAt time.Time
}

func (e *relayHTTPError) Error() string { return fmt.Sprintf("relay returned HTTP %d", e.status) }

// RelayRetryAt is an absolute deadline so concurrent requests and the queue
// watcher observe the same backoff instead of extending it on every retry.
func RelayRetryAt(err error) time.Time {
	var status *relayHTTPError
	if errors.As(err, &status) {
		return status.retryAt
	}
	return time.Time{}
}

func relayRejection(res *http.Response) error {
	err := &relayHTTPError{status: res.StatusCode}
	raw := res.Header.Get("Retry-After")
	if !RelayUnavailable(err) || (raw == "" && err.status != http.StatusTooManyRequests) {
		return err
	}
	now := time.Now()
	delay := time.Second
	if seconds, e := strconv.ParseUint(raw, 10, 64); e == nil {
		delay = time.Duration(min(seconds, 60)) * time.Second
	} else if at, e := http.ParseTime(raw); e == nil {
		delay = at.Sub(now)
	}
	err.retryAt = now.Add(max(time.Second, min(delay, time.Minute)))
	return err
}

// RelayUnavailable distinguishes interrupted transfers from an invalid signature,
// a conflicting revision or a rejected credential. Only the former need a wake-up.
func RelayUnavailable(err error) bool {
	var status *relayHTTPError
	if errors.As(err, &status) {
		switch status.status {
		case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusBadGateway,
			http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		}
		return false
	}
	var op *net.OpError
	var timeout net.Error
	return errors.As(err, &op) || (errors.As(err, &timeout) && timeout.Timeout()) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func request(ctx context.Context, a *vault.Access, token, method, suffix string, data []byte, limit int64) ([]byte, int, error) {
	if suffix == "/head" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, headTimeout)
		defer cancel()
	}
	body, status, err := requestOnce(ctx, a, token, method, suffix, data, limit)
	if err == nil || method != http.MethodGet || ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
		return body, status, err
	}
	// The tablet transport already handles stale connections during dial.
	// Retry one interrupted response, respecting explicit server backoff.
	if status == 0 || !RelayRetryAt(err).IsZero() || !RelayUnavailable(err) {
		return nil, status, err
	}
	select {
	case <-ctx.Done():
		return nil, status, ctx.Err()
	case <-time.After(250 * time.Millisecond):
		return requestOnce(ctx, a, token, method, suffix, data, limit)
	}
}

func requestOnce(ctx context.Context, a *vault.Access, token, method, suffix string, data []byte, limit int64) ([]byte, int, error) {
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
	if !wire.ValidID(a.Vault) {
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
	if suffix == "/chatgpt" {
		req.Header.Set(wire.MCPProjectionHeader, strconv.Itoa(wire.MCPProjectionVersion))
	}
	if strings.HasPrefix(suffix, "/proposals/watch/") {
		req.Header.Set("X-Rmcsv-Watch-Details", "1")
	}
	if method == "PUT" {
		kind := "application/json"
		if strings.HasPrefix(suffix, "/objects/") || strings.HasPrefix(suffix, "/chatgpt/") || suffix == "/screen" {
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
		return nil, res.StatusCode, relayRejection(res)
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
	if !wire.ValidID(id) {
		return nil, errors.New("invalid encrypted object address")
	}
	b, _, err := request(ctx, a, a.ReadToken, "GET", "/objects/"+id, nil, int64(limit))
	if err == nil && digest(b) != id {
		err = errors.New("encrypted object checksum mismatch")
	}
	return b, err
}

// Publication only needs proof of the stored ciphertext digest. Hash the read-back
// in one pass without retaining another copy of the object on the tablet.
func verifyObject(ctx context.Context, a *vault.Access, id string) error {
	if !wire.ValidID(id) {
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

// The caller must read back the ciphertext, individually or in a batch,
// before the object can be referenced from a signed revision.
func putObject(ctx context.Context, o *vault.Owner, kind string, plaintext []byte) (string, error) {
	b, err := vault.Seal(o.Key, kind, plaintext)
	if err != nil {
		return "", err
	}
	id := digest(b)
	if _, _, err = request(ctx, &o.Access, o.WriteToken, "PUT", "/objects/"+id, b, 4096); err != nil {
		return "", err
	}
	return id, nil
}

func putVerified(ctx context.Context, o *vault.Owner, kind string, plaintext []byte) (string, error) {
	id, err := putObject(ctx, o, kind, plaintext)
	if err != nil {
		return "", err
	}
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
