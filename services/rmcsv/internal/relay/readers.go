package relay

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"

	"rmcsv/internal/wire"
)

const readerGrantLimit = 96 << 10
const maxReaderGrants = 128

type readerRecord struct {
	TokenHash string      `json:"token_hash"`
	Grant     *wire.Grant `json:"grant"`
}

func (record readerRecord) valid(vault, recipient string) bool {
	return wire.ValidID(record.TokenHash) && record.Grant != nil && record.Grant.Vault == vault &&
		record.Grant.Recipient == recipient && record.Grant.Validate() == nil
}

func (s *Store) readerPath(vault, recipient string) string {
	return filepath.Join(s.vaultDir(vault), "readers", recipient)
}

func (s *Store) readReaderGrant(vault, recipient string) (readerRecord, error) {
	var record readerRecord
	b, err := readSmall(s.readerPath(vault, recipient), readerGrantLimit)
	if err != nil {
		return record, err
	}
	if decodeRecordBytes(b, &record) != nil || !record.valid(vault, recipient) {
		return record, errDamaged
	}
	return record, nil
}

// Keep one immutable signed envelope per reader identity. The approved epoch
// and its checkpoint are inside the HPKE envelope, and are checked by endpoints.
func (s *Store) saveReaderGrant(vault, recipient string, record readerRecord) error {
	if !record.valid(vault, recipient) {
		return errInvalid
	}
	mu := s.stripe(vault)
	mu.Lock()
	defer mu.Unlock()
	if _, err := s.latestLocked(vault); err != nil {
		if errors.Is(err, errNoHead) {
			return errConflict
		}
		return err
	}
	path := s.readerPath(vault, recipient)
	dir := filepath.Dir(path)
	previous, err := s.readReaderGrant(vault, recipient)
	if err == nil {
		if record.TokenHash != previous.TokenHash || !bytes.Equal(record.Grant.Signature, previous.Grant.Signature) {
			return errConflict
		}
		return syncDir(dir)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err = os.Mkdir(dir, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if err = syncDir(filepath.Dir(dir)); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	names, readErr := d.Readdirnames(maxReaderGrants)
	d.Close()
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return readErr
	}
	if len(names) >= maxReaderGrants {
		return errMailboxLimit
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return putAtomic(path, s.staging(), func(f *os.File) error { _, err := f.Write(data); return err })
}

func (s *Store) serveReaderGrant(w http.ResponseWriter, r *http.Request, vault, recipient, token string) {
	switch r.Method {
	case http.MethodPut:
		if err := s.authorized(vault, token, true); err != nil {
			respondError(w, err)
			return
		}
		var record readerRecord
		if err := decodeRecord(r.Body, readerGrantLimit, &record); err != nil {
			respondError(w, err)
			return
		}
		if err := s.saveReaderGrant(vault, recipient, record); err != nil {
			respondError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case http.MethodGet:
		if token == "" {
			respondError(w, errUnauthorized)
			return
		}
		record, err := s.readReaderGrant(vault, recipient)
		if errors.Is(err, fs.ErrNotExist) {
			err = errUnauthorized
		}
		if err != nil {
			respondError(w, err)
			return
		}
		actual := sha256.Sum256([]byte(token))
		if subtle.ConstantTimeCompare([]byte(record.TokenHash), []byte(hex.EncodeToString(actual[:]))) != 1 {
			respondError(w, errUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(record.Grant)
	default:
		methodError(w, "GET, PUT")
	}
}
