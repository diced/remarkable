package main

import (
	"bufio"
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"rmcsv/internal/endpoint"
	"rmcsv/internal/library"
	"rmcsv/internal/nativesync"
	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

const nativeIndexLimit = 8 << 20
const nativeFileLimit = nativesync.MaxObjectSize

var nativeCRC = crc32.MakeTable(crc32.Castagnoli)

type nativeBackend struct {
	state, dir, source string
	roots              sync.Mutex
	rootBackoff        error     // guarded by roots
	rootRetryAt        time.Time // guarded by roots
	uploads            chan struct{}
	shareWake          chan struct{}
	inkWake            chan struct{}
	indexes            nativeIndexCache
}

func openNativeBackend(state string, sources ...string) (*nativeBackend, error) {
	var owner vault.Owner
	if err := vault.Load(state, &owner); err != nil {
		return nil, err
	}
	if owner.Checkpoint == nil {
		return nil, errBaseline
	}
	dir := filepath.Join(filepath.Dir(state), "native-sync", owner.Vault)
	if err := endpoint.ProtectActiveLibrary(dir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(dir, "objects"), 0700); err != nil {
		return nil, err
	}
	var source string
	if len(sources) > 0 {
		source = sources[0]
	}
	return &nativeBackend{state: state, dir: dir, source: source, uploads: make(chan struct{}, 2)}, nil
}

type nativeEntry struct {
	Hash, Name     string
	Children, Size int64
	Group          bool
}

// Cached lists are immutable. Actual file GETs and missing-object checks
// always authenticate the remote bytes, even when a parser result is warm.
type cachedNativeIndex struct {
	id, sha string
	entries []nativeEntry
	cost    int
}

type nativeIndexCache struct {
	mu     sync.Mutex
	lookup map[string]*list.Element
	recent list.List
	size   int
}

func (c *nativeIndexCache) get(id, sha string) ([]nativeEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el := c.lookup[id]
	if el == nil {
		return nil, false
	}
	record := el.Value.(*cachedNativeIndex)
	if record.sha != sha {
		return nil, false
	}
	c.recent.MoveToFront(el)
	return record.entries, true
}

func (c *nativeIndexCache) save(id, sha string, entries []nativeEntry) {
	const budget = 4 << 20
	cost := 384 + 80*len(entries)
	for _, e := range entries {
		cost += len(e.Hash) + len(e.Name)
	}
	if cost > budget {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lookup == nil {
		c.lookup = make(map[string]*list.Element)
	}
	if prior := c.lookup[id]; prior != nil {
		r := prior.Value.(*cachedNativeIndex)
		if r.sha == sha {
			c.recent.MoveToFront(prior)
			return
		}
		c.size -= r.cost
		c.recent.Remove(prior)
	}
	for c.size+cost > budget {
		oldest := c.recent.Back()
		r := oldest.Value.(*cachedNativeIndex)
		delete(c.lookup, r.id)
		c.size -= r.cost
		c.recent.Remove(oldest)
	}
	// Parsed fields can point into a much larger input line. Copy exactly
	// what was charged to the cache and detach from the caller's slice.
	saved := make([]nativeEntry, len(entries))
	for i, e := range entries {
		e.Hash, e.Name = strings.Clone(e.Hash), strings.Clone(e.Name)
		saved[i] = e
	}
	record := &cachedNativeIndex{id: strings.Clone(id), sha: strings.Clone(sha), cost: cost, entries: saved}
	c.lookup[record.id] = c.recent.PushFront(record)
	c.size += cost
}

func parseNativeIndex(r io.Reader, size int64) ([]nativeEntry, error) {
	if size > nativeIndexLimit {
		return nil, nativesync.ErrLimit
	}
	sc := bufio.NewScanner(r)
	if !sc.Scan() {
		return nil, nativesync.ErrInvalid
	}
	var expected int64 = -1
	switch sc.Text() {
	case "3":
	case "4":
		if !sc.Scan() {
			return nil, nativesync.ErrInvalid
		}
		v := strings.Split(sc.Text(), ":")
		if len(v) != 4 || v[0] != "0" || v[1] != "." {
			return nil, nativesync.ErrInvalid
		}
		var err error
		expected, err = strconv.ParseInt(v[2], 10, 64)
		total, e := strconv.ParseInt(v[3], 10, 64)
		if err != nil || e != nil || expected < 0 || expected > 50000 || total < 0 {
			return nil, nativesync.ErrInvalid
		}
	default:
		return nil, nativesync.ErrInvalid
	}
	seen := map[string]bool{}
	var entries []nativeEntry
	for sc.Scan() {
		if len(sc.Bytes()) == 0 {
			continue
		}
		entry, err := parseNativeEntry(sc.Text())
		if err != nil || seen[entry.Name] || len(entries) >= 50000 {
			return nil, nativesync.ErrInvalid
		}
		entries = append(entries, entry)
		seen[entry.Name] = true
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if expected >= 0 && expected != int64(len(entries)) {
		return nil, nativesync.ErrInvalid
	}
	return entries, nil
}

func parseNativeEntry(line string) (nativeEntry, error) {
	fields := strings.Split(line, ":")
	if len(fields) != 5 || !wire.ValidID(fields[0]) {
		return nativeEntry{}, nativesync.ErrInvalid
	}
	hash, kind, name := fields[0], fields[1], fields[2]
	if kind != "0" && kind != "80000000" {
		return nativeEntry{}, nativesync.ErrInvalid
	}
	// fs.ValidPath also requires valid UTF-8.
	if len(name) > 1024 || name == "." || !fs.ValidPath(name) || strings.ContainsRune(name, '\\') || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return nativeEntry{}, nativesync.ErrInvalid
	}
	children, childErr := strconv.ParseInt(fields[3], 10, 64)
	size, sizeErr := strconv.ParseInt(fields[4], 10, 64)
	if childErr != nil || sizeErr != nil || children < 0 || children > 50000 || size < 0 {
		return nativeEntry{}, nativesync.ErrInvalid
	}
	return nativeEntry{Hash: hash, Name: name, Children: children, Size: size, Group: kind == "80000000" || children > 0}, nil
}

func orderedNativeEntries(entries []nativeEntry) []nativeEntry {
	byName := func(a, b nativeEntry) int { return strings.Compare(a.Name, b.Name) }
	if slices.IsSortedFunc(entries, byName) {
		return entries
	}
	ordered := slices.Clone(entries)
	slices.SortFunc(ordered, byName)
	return ordered
}

func nativeLogical(entries []nativeEntry) string {
	entries = orderedNativeEntries(entries)
	sum := sha256.New()
	var digest [sha256.Size]byte
	for _, e := range entries {
		raw, _ := hex.AppendDecode(digest[:0], []byte(e.Hash))
		sum.Write(raw)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

func (b *nativeBackend) reference(id string) (library.NativeObject, error) {
	var r library.NativeObject
	if !wire.ValidID(id) {
		return r, nativesync.ErrInvalid
	}
	err := vault.Load(filepath.Join(b.dir, "objects", id), &r)
	return r, err
}
func (b *nativeBackend) remember(id string, ref library.NativeObject) error {
	name := filepath.Join(b.dir, "objects", id)
	other, err := b.reference(id)
	if errors.Is(err, os.ErrNotExist) {
		if err = vault.Create(name, &ref); !errors.Is(err, os.ErrExist) {
			return err
		}
		other, err = b.reference(id)
	}
	if err == nil && (other.Hash != ref.Hash || other.Size != ref.Size) {
		return nativesync.ErrConflict
	}
	return err
}

// Logical list addresses cover child hashes. Ordering and the v3/v4
// headers may differ; compare every named member before retaining the
// existing byte representation. A raw file cannot be replaced with a list.
func (b *nativeBackend) verifyAlternateIndex(ctx context.Context, id string, incoming []nativeEntry) error {
	prev, err := b.reference(id)
	if err != nil {
		return err
	}
	if prev.Hash == id {
		return nativesync.ErrConflict
	}
	stored, err := b.fetchIndex(ctx, id)
	if err != nil {
		return err
	}
	if !slices.Equal(orderedNativeEntries(stored), orderedNativeEntries(incoming)) {
		return nativesync.ErrConflict
	}
	return nil
}

// Keep small transfers in memory. Unknown lengths and large attachments
// use an unlinked file. The native reader only sees fully verified bytes.
func (b *nativeBackend) stage(size int64, fill func(io.Writer) (int64, error)) (nativesync.Blob, error) {
	var dst io.Writer
	var src io.ReaderAt
	var release func()
	var buf bytes.Buffer
	if size >= 0 && size <= wire.MaxBatchObjectBytes {
		buf.Grow(int(size))
		dst = &buf
		release = func() { clear(buf.Bytes()) }
	} else {
		file, err := os.CreateTemp(b.dir, "transfer-")
		if err != nil {
			return nativesync.Blob{}, err
		}
		if err = os.Remove(file.Name()); err != nil {
			file.Close()
			return nativesync.Blob{}, err
		}
		dst, src = file, file
		release = func() { file.Close() }
	}
	crc := crc32.New(nativeCRC)
	n, err := fill(io.MultiWriter(dst, crc))
	if err == nil && size >= 0 && n != size {
		err = nativesync.ErrInvalid
	}
	if err != nil {
		release()
		return nativesync.Blob{}, err
	}
	if src == nil {
		src = bytes.NewReader(buf.Bytes())
	}
	return nativesync.Blob{File: io.NewSectionReader(src, 0, n), CRC: nativesync.CRCText(crc.Sum32()), Close: release}, nil
}

// A local file or a buffered request body can keep returning data after
// the transfer is canceled. Stop between blocks, before staging the rest.
type stagingReader struct {
	ctx context.Context
	src io.Reader
}

func (r stagingReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(p)
}

func copyStaged(ctx context.Context, dst io.Writer, src io.Reader, size int64) (int64, error) {
	// Include one byte past the expected end to detect growth.
	buf := make([]byte, min(32<<10, size+1))
	defer clear(buf)
	n, err := io.CopyBuffer(dst, io.LimitReader(stagingReader{ctx, src}, size+1), buf)
	if err == nil {
		err = ctx.Err()
	}
	return n, err
}

func (b *nativeBackend) Put(ctx context.Context, id string, src io.Reader, size int64, claimed string) (string, error) {
	if !wire.ValidID(id) {
		return "", nativesync.ErrInvalid
	}
	select {
	case b.uploads <- struct{}{}:
		defer func() { <-b.uploads }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	var owner vault.Owner
	if err := vault.Load(b.state, &owner); err != nil {
		return "", err
	}
	limit := int64(nativeFileLimit)
	if size >= 0 {
		limit = min(size, limit)
	}
	sum := sha256.New()
	blob, err := b.stage(size, func(dst io.Writer) (int64, error) {
		return copyStaged(ctx, io.MultiWriter(dst, sum), src, limit)
	})
	if err != nil {
		return "", err
	}
	defer blob.Close()
	length := blob.File.Size()
	if length > nativeFileLimit {
		return "", nativesync.ErrLimit
	}
	actual := blob.CRC
	if err = nativesync.CheckCRC(claimed, actual); err != nil {
		return "", err
	}
	sha := hex.EncodeToString(sum.Sum(nil))
	var uploadedIndex []nativeEntry
	if sha != id {
		entries, e := parseNativeIndex(io.NewSectionReader(blob.File, 0, length), length)
		if e != nil || nativeLogical(entries) != id {
			return "", nativesync.ErrInvalid
		}
		uploadedIndex = entries
	}
	old, err := b.reference(id)
	if err == nil {
		if old.Hash != sha || old.Size != length {
			if sha == id {
				return "", nativesync.ErrConflict
			}
			if e := b.verifyAlternateIndex(ctx, id, uploadedIndex); e != nil {
				return "", e
			}
			return actual, nil
		}
		// Validate upstream presence on retry as well; the previous response
		// might have been lost or the administrator might have restored storage.
		if err = library.FetchNativeObject(ctx, &owner, old, io.Discard); err != nil {
			return "", err
		}
		if uploadedIndex != nil {
			b.indexes.save(id, sha, uploadedIndex)
		}
		return actual, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	ref, err := library.StoreNativeObject(ctx, &owner, blob.File)
	if err == nil {
		err = b.remember(id, ref)
		if err == nil && uploadedIndex != nil {
			// The upload was read back and the logical index already parsed.
			// The following root commit can reuse that exact representation.
			b.indexes.save(id, sha, uploadedIndex)
		} else if errors.Is(err, nativesync.ErrConflict) && sha != id {
			// Another upload may have installed its representation first.
			err = b.verifyAlternateIndex(ctx, id, uploadedIndex)
		}
	}
	return actual, err
}

func (b *nativeBackend) Open(ctx context.Context, id string) (nativesync.Blob, error) {
	var blob nativesync.Blob
	ref, err := b.reference(id)
	if err != nil {
		return blob, err
	}
	var owner vault.Owner
	if err = vault.Load(b.state, &owner); err != nil {
		return blob, err
	}
	blob, err = b.stage(ref.Size, func(dst io.Writer) (int64, error) {
		return ref.Size, library.FetchNativeObject(ctx, &owner, ref, dst)
	})
	blob.SHA = ref.Hash
	return blob, err
}

func (b *nativeBackend) writeIndex(ctx context.Context, entries []nativeEntry, root bool) (nativeEntry, error) {
	var out nativeEntry
	if len(entries) > 50000 {
		return out, nativesync.ErrLimit
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	var payload bytes.Buffer
	for _, e := range entries {
		if e.Size > (1<<63-1)-out.Size {
			return out, nativesync.ErrLimit
		}
		out.Size += e.Size
	}
	if root {
		fmt.Fprintf(&payload, "4\n0:.:%d:%d\n", len(entries), out.Size)
	} else {
		payload.WriteString("3\n")
	}
	for _, e := range entries {
		fmt.Fprintf(&payload, "%s:0:%s:%d:%d\n", e.Hash, e.Name, e.Children, e.Size)
	}
	if payload.Len() > nativeIndexLimit {
		return out, nativesync.ErrLimit
	}
	serializedSHA := digest(payload.Bytes())
	out.Hash = serializedSHA
	if !root {
		out.Hash = nativeLogical(entries)
	}
	out.Children = int64(len(entries))
	out.Group = true
	if prev, e := b.reference(out.Hash); e == nil {
		if prev.Hash != serializedSHA {
			if root || prev.Hash == out.Hash {
				return out, nativesync.ErrConflict
			}
			stored, err := b.index(ctx, out.Hash)
			if err != nil {
				return out, err
			}
			if !slices.Equal(orderedNativeEntries(stored), entries) {
				return out, nativesync.ErrConflict
			}
		}
		return out, nil
	} else if !errors.Is(e, os.ErrNotExist) {
		return out, e
	}
	_, err := b.Put(ctx, out.Hash, &payload, int64(payload.Len()), "")
	if err == nil {
		b.indexes.save(out.Hash, serializedSHA, entries)
	}
	return out, err
}
