// Package relay stores content-addressed ciphertext and immutable tablet-signed revisions.
package relay

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"rmcsv/internal/wire"
)

const format = "rmcsv opaque vault storage v2\n"
const MaxObject = 32 << 20
const maxHead = 8192

var (
	errNoHead       = errors.New("vault has no published revision")
	errConflict     = errors.New("revision or registration conflict")
	errInvalid      = errors.New("invalid input")
	errTooLarge     = errors.New("object too large")
	errUnauthorized = errors.New("invalid credential")
	errDamaged      = errors.New("storage inconsistent")
)

type credentials struct {
	ReadHash  string `json:"read_hash"`
	WriteHash string `json:"write_hash"`
}

// One entry per ciphertext prefix bounds memory independently of the number of
// vaults. Collisions between vaults only cause another parent directory sync.
type objectShard struct {
	mu  sync.Mutex
	dir string
}

type verifiedRevision struct {
	record []byte
	head   wire.Head
}

type Store struct {
	dir       string
	lock      *os.File
	provision [32]byte
	// A stripe serializes creation and commits for one vault. Reads of
	// immutable objects and writes to independent temp files can proceed.
	stripes      [32]sync.Mutex
	shards       [256]objectShard
	heads        sync.Map // vault ID -> latest signed head
	verified     [256]atomic.Pointer[verifiedRevision]
	feeds        sync.Map // vault ID -> *desktopFeed, guarded by the vault stripe
	observers    chan struct{}
	ink          sync.Map // vault ID -> *inkStore
	sizes        sync.Map // directory path -> *sizeScan in progress, then totals
	uploads      chan struct{}
	batchBuffers chan []byte
	live         liveViewers
	ice          []byte
	proposalWake sync.Map // vault ID -> channel for the single waiting tablet, protected by stripe
	links        mailboxes
	accounts     accountIndex
}

func Open(dir, token string) (*Store, error) {
	if !validToken(token) {
		return nil, errors.New("provisioning token must contain 32 to 256 printable non-space ASCII characters")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("data directory must be a directory")
	}
	lock, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	if err = lockDirectory(lock); err != nil {
		lock.Close()
		return nil, err
	}
	st := &Store{
		dir: dir, lock: lock, provision: sha256.Sum256([]byte(token)),
		uploads: make(chan struct{}, 8), batchBuffers: make(chan []byte, 2),
		observers: make(chan struct{}, 256),
	}
	if err = st.initialize(); err != nil {
		lock.Close()
		return nil, err
	}
	return st, nil
}

func (s *Store) Close() error { return s.lock.Close() }

func (s *Store) initialize() error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	marker := filepath.Join(s.dir, "FORMAT")
	if len(entries) == 0 {
		if err := writeAtomic(marker, []byte(format)); err != nil {
			return err
		}
	} else {
		for _, ent := range entries {
			if (ent.Name() != "FORMAT" || !ent.Type().IsRegular()) && ((ent.Name() != "vaults" && ent.Name() != ".staging-v2" && ent.Name() != "website-logins" && ent.Name() != "accounts") || !ent.IsDir()) {
				return errors.New("expected a fresh v2 data volume; existing directory left untouched")
			}
		}
		got, err := readSmall(marker, 128)
		if err != nil || string(got) != format {
			return errors.New("unrecognized storage format; existing directory left untouched")
		}
	}
	if err := os.Mkdir(filepath.Join(s.dir, "vaults"), 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if err := os.Mkdir(s.phraseDirectory(), 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if err := os.Mkdir(s.staging(), 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	// This directory only holds unpublished writes. With the volume locked,
	// an interrupted request cannot still own any of the entries.
	pending, err := os.ReadDir(s.staging())
	if err != nil {
		return err
	}
	for _, entry := range pending {
		switch {
		case strings.HasPrefix(entry.Name(), ".writing-") && entry.Type().IsRegular():
			err = os.Remove(filepath.Join(s.staging(), entry.Name()))
		case strings.HasPrefix(entry.Name(), ".creating-") && entry.IsDir():
			err = os.RemoveAll(filepath.Join(s.staging(), entry.Name()))
		default:
			return errors.New("unexpected entry in relay staging directory")
		}
		if err != nil {
			return err
		}
	}
	if err := s.loadAccounts(); err != nil {
		return err
	}
	return syncDir(s.dir)
}

func (s *Store) staging() string { return filepath.Join(s.dir, ".staging-v2") }

func validToken(s string) bool {
	if len(s) < 32 || len(s) > 256 {
		return false
	}
	for i := range len(s) {
		if s[i] < 33 || s[i] > 126 {
			return false
		}
	}
	return true
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// putAtomic publishes a fully synced temporary file on the same filesystem.
func putAtomic(name, tempDir string, fill func(*os.File) error) error {
	dir := filepath.Dir(name)
	f, err := os.CreateTemp(tempDir, ".writing-")
	if err != nil {
		return err
	}
	temp := f.Name()
	defer os.Remove(temp)
	err = fill(f)
	if err == nil {
		err = f.Sync()
	}
	cerr := f.Close()
	if err != nil {
		return err
	}
	if cerr != nil {
		return cerr
	}
	if err = os.Rename(temp, name); err != nil {
		return err
	}
	return syncDir(dir)
}

func writeAtomic(name string, data []byte) error {
	return putAtomic(name, filepath.Dir(name), func(f *os.File) error { _, err := f.Write(data); return err })
}

func readSmall(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(b)) > limit {
		return nil, errDamaged
	}
	return b, err
}

func (s *Store) vaultDir(id string) string { return filepath.Join(s.dir, "vaults", id) }
func (s *Store) stripe(id string) *sync.Mutex {
	return &s.stripes[sha256.Sum256([]byte(id))[0]%byte(len(s.stripes))]
}

func (s *Store) credential(id string) (credentials, error) {
	var c credentials
	b, err := readSmall(filepath.Join(s.vaultDir(id), "auth.json"), 1024)
	if err != nil {
		return c, err
	}
	if err = json.Unmarshal(b, &c); err != nil || !wire.ValidID(c.ReadHash) || !wire.ValidID(c.WriteHash) || c.ReadHash == c.WriteHash {
		return c, errDamaged
	}
	return c, nil
}

func (s *Store) authorized(id, token string, write bool) error {
	if !validToken(token) {
		return errUnauthorized
	}
	c, err := s.credential(id)
	if errors.Is(err, fs.ErrNotExist) {
		return errUnauthorized
	}
	if err != nil {
		return err
	}
	hash := sha256.Sum256([]byte(token))
	actual := []byte(hex.EncodeToString(hash[:]))
	w := subtle.ConstantTimeCompare(actual, []byte(c.WriteHash))
	r := subtle.ConstantTimeCompare(actual, []byte(c.ReadHash))
	if w == 1 || (!write && r == 1) {
		return nil
	}
	return errUnauthorized
}

func (s *Store) register(id string, c credentials) error {
	if !wire.ValidID(c.ReadHash) || !wire.ValidID(c.WriteHash) || c.ReadHash == c.WriteHash {
		return errInvalid
	}
	mu := s.stripe(id)
	mu.Lock()
	defer mu.Unlock()
	old, err := s.credential(id)
	if err == nil {
		if old != c {
			return errConflict
		}
		return syncDir(filepath.Join(s.dir, "vaults"))
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	dest := s.vaultDir(id)
	base := filepath.Dir(dest)
	tmp, err := os.MkdirTemp(s.staging(), ".creating-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for _, sub := range []string{"objects", "revisions"} {
		if err := os.Mkdir(filepath.Join(tmp, sub), 0700); err != nil {
			return err
		}
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if err = writeAtomic(filepath.Join(tmp, "auth.json"), b); err != nil {
		return err
	}
	if err = os.Rename(tmp, dest); err != nil {
		return err
	}
	return syncDir(base)
}

func (s *Store) openObject(id, hash string, limit int64) (*os.File, int64, error) {
	f, err := os.Open(s.objectPath(id, hash))
	if err != nil {
		return nil, 0, err
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > limit {
		f.Close()
		return nil, 0, errDamaged
	}
	return f, st.Size(), nil
}

func (s *Store) objectPath(id, hash string) string {
	return filepath.Join(s.vaultDir(id), "objects", hash[:2], hash[2:])
}

// A successful object acknowledgement requires both the file and the shard
// directory entry to survive a crash. Remember which parent entries we synced.
func (s *Store) prepareObjectShard(dir, prefix string) error {
	index, err := strconv.ParseUint(prefix, 16, 8)
	if err != nil {
		return errInvalid
	}
	shard := &s.shards[index]
	shard.mu.Lock()
	defer shard.mu.Unlock()

	err = os.Mkdir(dir, 0700)
	if errors.Is(err, fs.ErrExist) {
		if shard.dir == dir {
			return nil
		}
	} else if err != nil {
		return err
	}
	// Clear any previous success before syncing a newly created or reopened
	// shard. A retry after a failed sync must attempt it again.
	shard.dir = ""
	if err = syncDir(filepath.Dir(dir)); err != nil {
		return err
	}
	shard.dir = dir
	return nil
}

func (s *Store) putObject(id, hash string, src io.Reader) error {
	path := s.objectPath(id, hash)
	defer s.sizes.Delete(filepath.Dir(path))
	return putAtomic(path, s.staging(), func(f *os.File) error {
		sum := sha256.New()
		n, err := io.Copy(io.MultiWriter(f, sum), io.LimitReader(src, MaxObject+1))
		if err != nil {
			return err
		}
		if n > MaxObject {
			return errTooLarge
		}
		if n == 0 || hash != hex.EncodeToString(sum.Sum(nil)) {
			return errInvalid
		}
		return s.prepareObjectShard(filepath.Dir(path), hash[:2])
	})
}

func (s *Store) revisions(id string) string { return filepath.Join(s.vaultDir(id), "revisions") }

// The signature is the only mutable field shared by copies of a signed head.
func cloneHead(h wire.Head) wire.Head {
	h.Signature = bytes.Clone(h.Signature)
	return h
}

func (s *Store) revision(id string, n uint64) (wire.Head, error) {
	b, err := readSmall(filepath.Join(s.revisions(id), strconv.FormatUint(n, 10)), maxHead)
	if err != nil {
		return wire.Head{}, err
	}
	// Readers often retry the same signed range. Always reread the file so
	// missing or damaged history remains visible. Only reuse verification
	// for the same vault, sequence and exact bytes, even on slot collisions.
	slot := &s.verified[byte(n)^sha256.Sum256([]byte(id))[0]]
	v := slot.Load()
	if v == nil || v.head.Sequence != n || v.head.Vault != id || !bytes.Equal(v.record, b) {
		v = &verifiedRevision{record: b}
		if err = json.Unmarshal(b, &v.head); err != nil || v.head.Sequence != n || v.head.Vault != id || v.head.Verify() != nil {
			return v.head, errDamaged
		}
		// Canonical heads fit in 512 bytes. Keep the cache small even if a
		// valid on-disk record includes extra whitespace.
		if len(b) <= 512 {
			slot.Store(v)
		}
	}
	return cloneHead(v.head), nil
}

// The atomic installation of revisions/N is the only commit point. There is no
// second mutable HEAD file that could lag the revision after power loss.
func (s *Store) latestLocked(id string) (wire.Head, error) {
	if value, ok := s.heads.Load(id); ok {
		return cloneHead(value.(wire.Head)), nil
	}
	dir, err := os.Open(s.revisions(id))
	if err != nil {
		return wire.Head{}, err
	}
	defer dir.Close()
	var max, count uint64
	for {
		entries, err := dir.ReadDir(256)
		if err != nil && err != io.EOF {
			return wire.Head{}, err
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".writing-") && e.Type().IsRegular() {
				continue
			}
			n, convErr := strconv.ParseUint(e.Name(), 10, 64)
			if convErr != nil || n == 0 || strconv.FormatUint(n, 10) != e.Name() || !e.Type().IsRegular() {
				return wire.Head{}, errDamaged
			}
			count++
			if n > max {
				max = n
			}
		}
		if err == io.EOF {
			break
		}
	}
	if count != max {
		return wire.Head{}, errDamaged
	}
	if max == 0 {
		return wire.Head{}, errNoHead
	}
	h, err := s.revision(id, max)
	if err == nil {
		s.heads.Store(id, cloneHead(h))
	}
	return h, err
}

func (s *Store) latest(id string) (wire.Head, error) {
	mu := s.stripe(id)
	mu.Lock()
	defer mu.Unlock()
	return s.latestLocked(id)
}

func (s *Store) commit(id string, h wire.Head) error {
	if h.Vault != id || h.Verify() != nil || !wire.ValidID(h.Manifest) {
		return errInvalid
	}
	mu := s.stripe(id)
	mu.Lock()
	defer mu.Unlock()
	last, err := s.latestLocked(id)
	if err != nil && !errors.Is(err, errNoHead) {
		return err
	}
	if h.Sequence <= last.Sequence {
		old, err := s.revision(id, h.Sequence)
		if err != nil {
			return err
		}
		if old.ID() != h.ID() {
			return errConflict
		}
		return syncDir(s.revisions(id))
	}
	if last.Sequence == ^uint64(0) || h.Sequence != last.Sequence+1 || (last.Sequence == 0 && h.Parent != "") || (last.Sequence != 0 && h.Parent != last.ID()) {
		return errConflict
	}
	obj, err := os.Stat(s.objectPath(id, h.Manifest))
	if errors.Is(err, fs.ErrNotExist) {
		return errConflict
	}
	if err != nil {
		return err
	}
	if !obj.Mode().IsRegular() || obj.Size() == 0 || obj.Size() > MaxObject {
		return errDamaged
	}
	b, err := json.Marshal(h)
	if err != nil {
		return err
	}
	dir := s.revisions(id)
	path := filepath.Join(dir, strconv.FormatUint(h.Sequence, 10))
	// The stripe serializes revision appends. Only a measurement completed
	// before this write can safely be advanced without rescanning history.
	before, _ := s.sizes.Load(dir)
	err = putAtomic(path, s.staging(), func(f *os.File) error { _, err := f.Write(b); return err })
	if err != nil {
		// The rename may have succeeded before a directory sync failed.
		s.sizes.Delete(dir)
		s.heads.Delete(id)
		return err
	}
	if sum, ready := before.(totals); ready && uint64(sum.Count) == last.Sequence {
		sum.Count++
		sum.Bytes += int64(len(b))
		s.sizes.Store(dir, sum)
	} else {
		s.sizes.Delete(dir)
	}
	s.heads.Store(id, cloneHead(h))
	s.changedLocked(id, "revision")
	return nil
}

func decodeRecord(r io.Reader, limit int64, dest any) error {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return errInvalid
	}
	if int64(len(b)) > limit {
		return errTooLarge
	}
	return decodeRecordBytes(b, dest)
}

// Disk records have already been size-checked by readSmall.
func decodeRecordBytes(b []byte, dest any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(dest); err != nil {
		return errInvalid
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return errInvalid
	}
	return nil
}

func ProvisionToken(file string) (string, error) {
	data, err := readSmall(file, 258)
	if err != nil {
		return "", fmt.Errorf("cannot read provisioning credential: %w", err)
	}
	token := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	if !validToken(token) {
		return "", errors.New("invalid provisioning credential")
	}
	return token, nil
}
