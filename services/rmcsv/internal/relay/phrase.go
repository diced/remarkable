package relay

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"

	"rmcsv/internal/wire"
)

const phraseLimit = 128 << 10

func (s *Store) phraseDirectory() string { return filepath.Join(s.dir, "website-logins") }

func (s *Store) servePassphrase(w http.ResponseWriter, r *http.Request, vaultID, token string) {
	path := filepath.Join(s.phraseDirectory(), vaultID)
	var record wire.PassphraseRecord
	valid := func() bool {
		return record.Version == 1 && len(record.Sealed) >= 28 && len(record.Sealed) <= 96<<10 && wire.ValidID(record.TokenHash)
	}
	switch r.Method {
	case http.MethodPut:
		if err := s.authorized(vaultID, token, true); err != nil {
			respondError(w, err)
			return
		}
		if err := decodeRecord(r.Body, phraseLimit, &record); err != nil {
			respondError(w, err)
			return
		}
		if !valid() {
			respondError(w, errInvalid)
			return
		}
		mu := s.stripe(vaultID)
		mu.Lock()
		defer mu.Unlock()
		if _, err := s.latestLocked(vaultID); err != nil {
			respondError(w, err)
			return
		}
		err := putAtomic(path, s.staging(), func(f *os.File) error { return json.NewEncoder(f).Encode(record) })
		if err != nil {
			respondError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case http.MethodGet:
		if token == "" {
			respondError(w, errUnauthorized)
			return
		}
		raw, err := readSmall(path, phraseLimit)
		if errors.Is(err, fs.ErrNotExist) {
			err = errUnauthorized
		}
		if err != nil {
			respondError(w, err)
			return
		}
		if decodeRecordBytes(raw, &record) != nil || !valid() {
			respondError(w, errDamaged)
			return
		}
		hash := sha256.Sum256([]byte(token))
		if subtle.ConstantTimeCompare([]byte(record.TokenHash), []byte(hex.EncodeToString(hash[:]))) != 1 {
			respondError(w, errUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(record.PassphraseBox)
	default:
		methodError(w, "GET, PUT")
	}
}
