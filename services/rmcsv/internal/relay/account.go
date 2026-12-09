package relay

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"rmcsv/internal/wire"
)

// Each immutable directory name encodes one complete claim. Creating it is a
// single filesystem operation. The in-memory maps are rebuilt under the volume
// lock on startup and serve as indexes for the two uniqueness constraints.
type accountIndex struct {
	mu        sync.RWMutex
	byAccount map[string]string
	byVault   map[string]string
}

func (s *Store) accountsDir() string { return filepath.Join(s.dir, "accounts") }

func (s *Store) loadAccounts() error {
	dir := s.accountsDir()
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	claims, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	s.accounts.byAccount = make(map[string]string, len(claims))
	s.accounts.byVault = make(map[string]string, len(claims))
	for _, claim := range claims {
		account, vault, ok := strings.Cut(claim.Name(), ".")
		if !ok || !claim.IsDir() || !wire.ValidID(account) || !wire.ValidID(vault) ||
			s.accounts.byAccount[account] != "" || s.accounts.byVault[vault] != "" {
			return errDamaged
		}
		s.accounts.byAccount[account] = vault
		s.accounts.byVault[vault] = account
	}
	return nil
}

func (s *Store) claimAccount(account, vault string) error {
	if _, err := s.latest(vault); err != nil {
		return err
	}
	s.accounts.mu.Lock()
	defer s.accounts.mu.Unlock()
	if owner := s.accounts.byAccount[account]; owner != "" && owner != vault {
		return errConflict
	}
	if name := s.accounts.byVault[vault]; name != "" && name != account {
		return errConflict
	}
	dir := s.accountsDir()
	if s.accounts.byVault[vault] == "" {
		if err := os.Mkdir(filepath.Join(dir, account+"."+vault), 0700); err != nil {
			return err
		}
		s.accounts.byAccount[account] = vault
		s.accounts.byVault[vault] = account
	}
	// Retrying the same claim also retries an interrupted directory sync.
	return syncDir(dir)
}

// Parse a single, case-sensitive field. Reject duplicate keys, even when
// both values are identical, and reject trailing JSON before taking a claim.
func readAccount(body io.Reader) (string, error) {
	var raw json.RawMessage
	if err := decodeRecord(body, 256, &raw); err != nil {
		return "", err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return "", errInvalid
	}
	key, err := dec.Token()
	if err != nil || key != "account" {
		return "", errInvalid
	}
	var account string
	if dec.Decode(&account) != nil || !wire.ValidID(account) || dec.More() {
		return "", errInvalid
	}
	return account, nil
}

func (s *Store) registerAccount(w http.ResponseWriter, r *http.Request, vault, token string) {
	if r.Method != http.MethodPut {
		methodError(w, "PUT")
		return
	}
	if err := s.authorized(vault, token, true); err != nil {
		respondError(w, err)
		return
	}
	account, err := readAccount(r.Body)
	if err == nil {
		err = s.claimAccount(account, vault)
	}
	if err != nil {
		respondError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Store) lookupAccount(w http.ResponseWriter, r *http.Request, account string) {
	if r.Method != http.MethodGet {
		methodError(w, "GET")
		return
	}
	s.accounts.mu.RLock()
	vault := s.accounts.byAccount[account]
	s.accounts.mu.RUnlock()
	if vault == "" {
		http.NotFound(w, r)
		return
	}
	// Setup can reserve a name before the user finishes choosing a password.
	info, err := os.Lstat(filepath.Join(s.phraseDirectory(), vault))
	if errors.Is(err, fs.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		respondError(w, err)
		return
	}
	if !info.Mode().IsRegular() {
		respondError(w, errDamaged)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"vault": vault})
}
