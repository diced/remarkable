package library

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"rmcsv/internal/endpoint"
	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

const chunkSize = 1 << 20
const maxSnapshotEntries = 200000

type manifest struct {
	Version     int     `json:"version"`
	Epoch       uint64  `json:"epoch"`
	Entries     []entry `json:"entries"`
	encodedSize int
}

type entry struct {
	Path   string   `json:"path"`
	Dir    bool     `json:"dir,omitempty"`
	Size   int64    `json:"size,omitempty"`
	Hash   string   `json:"hash,omitempty"`
	Chunks []string `json:"chunks,omitempty"`
}

func (m *manifest) sameFiles(other *manifest) bool {
	return other != nil && m.Epoch == other.Epoch && slices.EqualFunc(m.Entries, other.Entries, func(a, b entry) bool {
		return a.Path == b.Path && a.Dir == b.Dir && a.Size == b.Size && a.Hash == b.Hash && slices.Equal(a.Chunks, b.Chunks)
	})
}

func (m *manifest) validate() error {
	if m.Version != 2 || m.Epoch == 0 || len(m.Entries) > maxSnapshotEntries {
		return errors.New("unsupported or oversized snapshot")
	}
	directories := make(map[string]bool)
	last := ""
	for _, e := range m.Entries {
		if !fs.ValidPath(e.Path) || e.Path == "." || len(e.Path) > 4096 || strings.ContainsAny(e.Path, "\x00\\") || e.Path <= last {
			return errors.New("snapshot has an invalid, duplicated or unordered path")
		}
		if parent := path.Dir(e.Path); parent != "." && !directories[parent] {
			return errors.New("missing snapshot parent directory")
		}
		last = e.Path
		if e.Dir {
			if e.Size != 0 || e.Hash != "" || len(e.Chunks) != 0 {
				return errors.New("directory contains file fields")
			}
			directories[e.Path] = true
			continue
		}
		if e.Size < 0 || e.Size > 1<<40 || !wire.ValidID(e.Hash) || int64(len(e.Chunks)) != (e.Size+chunkSize-1)/chunkSize {
			return errors.New("invalid snapshot file metadata")
		}
		for _, id := range e.Chunks {
			if !wire.ValidID(id) {
				return errors.New("invalid snapshot chunk address")
			}
		}
	}
	return nil
}

func epochKey(a *vault.Access, epoch uint64) []byte {
	if epoch == a.Epoch {
		return a.Key
	}
	return a.PreviousKeys[epoch]
}

func loadManifest(ctx context.Context, a *vault.Access, h *vault.Head) (*manifest, error) {
	if a == nil || h == nil || h.Vault != a.Vault || h.Verify() != nil {
		return nil, errors.New("invalid signed snapshot head")
	}
	object, err := getObject(ctx, a, h.Manifest, vault.MaxCiphertext)
	if err != nil {
		return nil, err
	}
	raw, epoch, err := a.OpenManifest(object)
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	var m manifest
	if err = json.Unmarshal(raw, &m); err != nil {
		return nil, errors.New("invalid encrypted manifest")
	}
	m.encodedSize = len(raw)
	if err = m.validate(); err != nil {
		return nil, err
	}
	if epoch != m.Epoch {
		// Older state can contain equivalent archived keys. Preserve that match
		// while keeping the current period distinct from any archived period.
		if epoch == a.Epoch || m.Epoch == a.Epoch || !bytes.Equal(epochKey(a, epoch), epochKey(a, m.Epoch)) {
			return nil, errors.New("snapshot epoch and decryption key disagree")
		}
	}
	return &m, nil
}

// List returns native relative filenames from the authenticated manifest.
func List(ctx context.Context, a *vault.Access) ([]string, *vault.Head, error) {
	tip, err := verifiedTip(ctx, a)
	if err != nil {
		return nil, nil, err
	}
	m, err := loadManifest(ctx, a, tip)
	if err != nil {
		return nil, nil, err
	}
	names := make([]string, 0, len(m.Entries))
	for _, e := range m.Entries {
		names = append(names, e.Path)
	}
	return names, tip, nil
}

func restoreFile(ctx context.Context, a *vault.Access, key []byte, r *os.Root, name string, e entry, chunks map[string][]byte) error {
	f, err := r.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = streamFileChunks(ctx, a, key, e, f, chunks); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	return f.Close()
}

func streamFile(ctx context.Context, a *vault.Access, key []byte, e entry, out io.Writer) error {
	return streamFileChunks(ctx, a, key, e, out, nil)
}

// Batch reads and single GETs share the same decryption and length checks.
func readChunk(ctx context.Context, a *vault.Access, key []byte, id string, size int, batch map[string][]byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	encrypted, ok := batch[id]
	if !ok {
		var err error
		encrypted, err = getObject(ctx, a, id, vault.CiphertextSize(size))
		if err != nil {
			return nil, err
		}
	}
	plain, err := vault.Open(key, "chunk", encrypted)
	if err != nil {
		return nil, err
	}
	if len(plain) != size {
		clear(plain)
		return nil, errors.New("snapshot chunk has incorrect length")
	}
	return plain, nil
}

var errFileChecksum = errors.New("snapshot file checksum mismatch")

// Most descriptors fit in one chunk. Return the verified buffer directly.
// Callers enforce their own format limits and clear the result after parsing.
func readDescriptor(ctx context.Context, a *vault.Access, key []byte, e entry, batch map[string][]byte) ([]byte, error) {
	if len(e.Chunks) == 1 {
		plain, err := readChunk(ctx, a, key, e.Chunks[0], int(e.Size), batch)
		if err != nil {
			return nil, err
		}
		if digest(plain) != e.Hash {
			clear(plain)
			return nil, errFileChecksum
		}
		return plain, nil
	}
	var buf bytes.Buffer
	buf.Grow(int(e.Size))
	if err := streamFileChunks(ctx, a, key, e, &buf, batch); err != nil {
		clear(buf.Bytes())
		return nil, err
	}
	return buf.Bytes(), nil
}

func streamFileChunks(ctx context.Context, a *vault.Access, key []byte, e entry, out io.Writer, batch map[string][]byte) error {
	sum := sha256.New()
	remaining := e.Size
	for _, id := range e.Chunks {
		size := int(min(int64(chunkSize), remaining))
		plain, err := readChunk(ctx, a, key, id, size, batch)
		if err != nil {
			return err
		}
		remaining -= int64(size)
		sum.Write(plain)
		n, err := out.Write(plain)
		clear(plain)
		if err != nil {
			return err
		}
		if n != size {
			return io.ErrShortWrite
		}
	}
	if remaining != 0 || hex.EncodeToString(sum.Sum(nil)) != e.Hash {
		return errFileChecksum
	}
	return nil
}

// Restore publishes the complete, verified directory at a previously unused path.
func Restore(ctx context.Context, a *vault.Access, dest string) (*vault.Head, error) {
	tip, err := verifiedTip(ctx, a)
	if err != nil {
		return nil, err
	}
	return restoreHead(ctx, a, dest, tip)
}

// RestoreRevision authenticates a historical head against independently trusted history.
// Its return value describes the restored snapshot and must never replace a newer checkpoint.
func RestoreRevision(ctx context.Context, a *vault.Access, dest string, sequence uint64) (*vault.Head, error) {
	tip, err := Historical(ctx, a, sequence)
	if err != nil {
		return nil, err
	}
	return restoreHead(ctx, a, dest, tip)
}

func restoreHead(ctx context.Context, a *vault.Access, dest string, tip *vault.Head) (*vault.Head, error) {
	dest, err := outputPath(dest)
	if err != nil {
		return nil, err
	}
	if err := endpoint.Missing(dest); err != nil {
		return nil, err
	}
	m, err := loadManifest(ctx, a, tip)
	if err != nil {
		return nil, err
	}
	parent := filepath.Dir(dest)
	stage, err := os.MkdirTemp(parent, ".rmcsv-restore-incomplete-*")
	if err != nil {
		return nil, err
	}
	original, err := os.Lstat(stage)
	if err != nil {
		return nil, err
	}
	published := false
	defer func() {
		if !published {
			if st, err := os.Lstat(stage); err == nil && os.SameFile(st, original) {
				_ = os.RemoveAll(stage)
			}
		}
	}()
	if err := restoreContents(ctx, a, m, stage); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := endpoint.RenameNewDirectory(stage, dest); err != nil {
		return nil, err
	}
	published = true
	if runtime.GOOS != "windows" {
		if err := syncParent(parent); err != nil {
			return nil, err
		}
	}
	return tip, nil
}

func restoreContents(ctx context.Context, a *vault.Access, m *manifest, stage string) error {
	r, err := os.OpenRoot(stage)
	if err != nil {
		return err
	}
	defer r.Close()
	marker, err := os.CreateTemp(stage, ".rmcsv-restore-incomplete-")
	if err != nil {
		return err
	}
	if err = marker.Sync(); err != nil {
		marker.Close()
		return err
	}
	if err = marker.Close(); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		if err = syncDir(r, "."); err != nil {
			return err
		}
	}
	// Persist the top-level entries too before retiring the incomplete marker.
	dirs := []string{"."}
	key := epochKey(a, m.Epoch)
	err = visitEntryBatches(ctx, a, slices.Values(m.Entries), func(e entry, chunks map[string][]byte) error {
		local, err := filepath.Localize(e.Path)
		if err != nil {
			return errors.New("snapshot path cannot be represented on this computer")
		}
		if e.Dir {
			dirs = append(dirs, local)
			return r.Mkdir(local, 0700)
		}
		return restoreFile(ctx, a, key, r, local, e, chunks)
	})
	if err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		for _, dir := range slices.Backward(dirs) {
			if err = syncDir(r, dir); err != nil {
				return err
			}
		}
	}
	if err = r.Remove(filepath.Base(marker.Name())); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		if err = syncDir(r, "."); err != nil {
			return err
		}
	}
	return nil
}

func syncDir(r *os.Root, path string) error {
	f, err := r.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func outputPath(dest string) (string, error) {
	if dest == "" {
		return "", errors.New("a new output path is required")
	}
	dest, err := filepath.Abs(dest)
	if err != nil {
		return "", err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(dest))
	if err != nil {
		return "", err
	}
	dest = filepath.Join(parent, filepath.Base(dest))
	native := filepath.ToSlash(dest) + "/"
	if strings.Contains(native, "/.local/share/remarkable/xochitl/") {
		return "", errors.New("choose an output outside the live notebook library")
	}
	return dest, nil
}

func syncParent(parent string) error {
	d, err := os.Open(parent)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
