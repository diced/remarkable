package library

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

type sourceItem struct {
	name string
	info fs.FileInfo
}

func inventory(ctx context.Context, root *os.Root) (items []sourceItem, err error) {
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if cancelled := ctx.Err(); cancelled != nil {
			return cancelled
		}
		if err != nil {
			return errors.New("unable to inventory the entire source")
		}
		if name == "." {
			return nil
		}
		// Finder creates this file when a user opens a tablet export on macOS.
		if runtime.GOOS == "darwin" && !d.IsDir() && d.Name() == ".DS_Store" {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return errors.New("source contains a link or special file")
		}
		if !fs.ValidPath(name) || strings.Contains(name, "\\") {
			return errors.New("source path is not portable")
		}
		if len(items) >= 100000 {
			return errors.New("source exceeds the inventory limit")
		}
		items = append(items, sourceItem{name, info})
		return nil
	})
	slices.SortFunc(items, func(a, b sourceItem) int { return strings.Compare(a.name, b.name) })
	return
}

func sameFile(a, b fs.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.Mode() == b.Mode() && a.ModTime().Equal(b.ModTime())
}

// Native exports may contain empty pages without stroke files. Descriptors and
// original PDF/EPUB attachments must still exist before a baseline is signed.
func checkNative(root *os.Root, items []sourceItem) error {
	have := make(map[string]int64, len(items))
	for _, item := range items {
		if !item.info.IsDir() {
			have[item.name] = item.info.Size()
		}
	}
	for _, item := range items {
		if item.name == ".rmcsv-capture-incomplete" || strings.HasPrefix(item.name, ".rmcsv-restore-incomplete-") {
			return errors.New("source is an incomplete capture or restore")
		}
		if strings.Contains(item.name, "/") {
			continue
		}
		stem, _, _ := strings.Cut(item.name, ".")
		if nativeID.MatchString(stem) && have[stem+".metadata"] == 0 {
			return errors.New("native document files are missing their metadata")
		}
	}
	readDescriptor := func(name string, dst any) error {
		if have[name] <= 0 || have[name] > 32<<20 {
			return errors.New("missing or oversized native descriptor")
		}
		f, err := root.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()
		// A large .content may contain extensive page metadata. Only its fileType is used.
		d := json.NewDecoder(io.LimitReader(f, 32<<20))
		if err = d.Decode(dst); err != nil {
			return errors.New("unreadable native library descriptor")
		}
		var extra any
		if d.Decode(&extra) != io.EOF {
			return errors.New("malformed native library descriptor")
		}
		return nil
	}
	return checkNativeDescriptors(have, func(names []string, content bool) ([]string, error) {
		return descriptorTypes(names, content, readDescriptor)
	})
}

var errNoNativeDocuments = errors.New("source has no complete native document; publication is on hold")

// Only these two fields are needed, even for large native page descriptors.
func descriptorTypes(names []string, content bool, read func(string, any) error) ([]string, error) {
	types := make([]string, len(names))
	for i, name := range names {
		if content {
			var desc struct {
				FileType string `json:"fileType"`
			}
			if err := read(name, &desc); err != nil {
				return nil, err
			}
			types[i] = desc.FileType
		} else {
			var meta struct {
				Type string `json:"type"`
			}
			if err := read(name, &meta); err != nil {
				return nil, err
			}
			types[i] = meta.Type
		}
	}
	return types, nil
}

func checkNativeDescriptors(have map[string]int64, readTypes func([]string, bool) ([]string, error)) error {
	var metadata []string
	for name := range have {
		if !strings.Contains(name, "/") && strings.HasSuffix(name, ".metadata") {
			metadata = append(metadata, name)
		}
	}
	documents := 0
	for batch := range slices.Chunk(metadata, wire.MaxBatchObjects) {
		kinds, err := readTypes(batch, false)
		if err != nil {
			return err
		}
		var contents []string
		for i, kind := range kinds {
			if kind == "CollectionType" {
				continue
			}
			name := strings.TrimSuffix(batch[i], ".metadata") + ".content"
			if kind != "DocumentType" || have[name] <= 0 {
				return errors.New("incomplete or unsupported native document")
			}
			contents = append(contents, name)
		}
		formats, err := readTypes(contents, true)
		if err != nil {
			return err
		}
		for i, format := range formats {
			original := strings.TrimSuffix(contents[i], ".content") + "." + format
			if err := CheckNativeContent(format, have[original] > 0); err != nil {
				return err
			}
		}
		documents += len(contents)
	}
	if documents == 0 {
		return errNoNativeDocuments
	}
	return nil
}

// CheckNativeContent applies the same source-file rules to an individual web
// import as to the complete snapshot that will eventually contain it.
func CheckNativeContent(format string, hasOriginal bool) error {
	switch format {
	case "pdf", "epub":
		if !hasOriginal {
			return errors.New("source is missing an original PDF or EPUB")
		}
	case "", "notebook":
	default:
		return errors.New("unrecognized native document format")
	}
	return nil
}

// One capture or publication reads its files sequentially using this buffer.
func sourceBuffer(items []sourceItem) []byte {
	size := int64(1)
	for _, item := range items {
		if !item.info.IsDir() {
			size = max(size, item.info.Size())
			if size >= chunkSize {
				return make([]byte, chunkSize)
			}
		}
	}
	return make([]byte, size)
}

func readSource(ctx context.Context, root *os.Root, item sourceItem, buf []byte, fn func([]byte) error) (string, error) {
	f, err := root.Open(filepath.FromSlash(item.name))
	if err != nil {
		return "", err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !sameFile(item.info, before) {
		return "", errors.New("source changed before reading")
	}
	hash := sha256.New()
	var total int64
	for {
		if err = ctx.Err(); err != nil {
			return "", err
		}
		n, readErr := io.ReadFull(f, buf)
		if readErr != nil && readErr != io.ErrUnexpectedEOF && readErr != io.EOF {
			return "", readErr
		}
		if n > 0 {
			total += int64(n)
			if total > before.Size() {
				return "", errors.New("source grew during publication")
			}
			hash.Write(buf[:n])
			if fn != nil {
				if err = fn(buf[:n]); err != nil {
					return "", err
				}
			}
		}
		if readErr != nil {
			break
		}
	}
	after, err := f.Stat()
	if err != nil || total != before.Size() || !sameFile(before, after) {
		return "", errors.New("source changed while reading")
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func sourceMatches(ctx context.Context, root *os.Root, item sourceItem, buf []byte, prior entry) (bool, error) {
	if prior.Path != item.name || prior.Dir || prior.Size != item.info.Size() {
		return false, nil
	}
	sum, err := readSource(ctx, root, item, buf, nil)
	return sum == prior.Hash, err
}

func uploadEntry(ctx context.Context, o *vault.Owner, root *os.Root, item sourceItem, buf []byte, chunkVerified func(int64)) (entry, error) {
	e := entry{Path: item.name, Dir: item.info.IsDir()}
	if e.Dir {
		return e, nil
	}
	e.Size = item.info.Size()
	sum, err := readSource(ctx, root, item, buf, func(b []byte) error {
		id, err := putVerified(ctx, o, "chunk", b)
		if err == nil {
			e.Chunks = append(e.Chunks, id)
			if chunkVerified != nil {
				chunkVerified(int64(len(b)))
			}
		}
		return err
	})
	e.Hash = sum
	return e, err
}

func sameHead(a, b *vault.Head) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.ID() == b.ID()
}

// The journal precedes the only request that can change the canonical head.
// Keeping it until the checkpoint is durable makes a lost response retryable.
func finishPending(ctx context.Context, o *vault.Owner, state string, h *vault.Head, resuming bool) error {
	if h.Vault != o.Vault || h.Verify() != nil {
		return errors.New("invalid locally journaled head")
	}
	tip, err := getHead(ctx, &o.Access, 0)
	if err != nil {
		return err
	}
	if !sameHead(o.Checkpoint, h) {
		var parent string
		sequence := uint64(1)
		if o.Checkpoint != nil {
			parent = o.Checkpoint.ID()
			sequence = o.Checkpoint.Sequence + 1
		}
		if h.Sequence != sequence || h.Parent != parent {
			return errors.New("journal does not extend local checkpoint")
		}
	}
	if !sameHead(tip, h) && (!sameHead(tip, o.Checkpoint) || sameHead(o.Checkpoint, h)) {
		return errors.New("relay head missing or diverged; publication held")
	}
	if resuming {
		m, err := loadManifest(ctx, &o.Access, h)
		if err != nil {
			return err
		}
		if err = verifyFiles(ctx, &o.Access, m); err != nil {
			return err
		}
	}
	if !sameHead(tip, h) {
		data, err := json.Marshal(h)
		if err != nil {
			return err
		}
		// If the PUT times out, allow three more seconds to confirm it.
		// Keep the journal for recovery if both responses stall.
		ctx, cancel := context.WithTimeout(ctx, headTimeout+3*time.Second)
		defer cancel()
		_, _, writeErr := request(ctx, &o.Access, o.WriteToken, "PUT", "/head", data, 4096)
		if writeErr != nil && (ctx.Err() != nil || !RelayRetryAt(writeErr).IsZero() || !RelayUnavailable(writeErr)) {
			return writeErr
		}
		// The relay may have durably committed the signed revision before its
		// reply was lost. Confirm the exact head before reporting a failed sync.
		tip, err = getHead(ctx, &o.Access, 0)
		if err != nil {
			return err
		}
		if !sameHead(tip, h) {
			if writeErr != nil && sameHead(tip, o.Checkpoint) {
				return writeErr
			}
			return errors.New("relay did not confirm the signed head")
		}
	}
	o.Checkpoint = h
	if err = vault.Save(state, o); err != nil {
		return err
	}
	return os.Remove(state + ".pending")
}

func Publish(ctx context.Context, o *vault.Owner, stateFile, source string) error {
	return PublishWithRemovals(ctx, o, stateFile, source, nil)
}

// ResumePublication verifies and finishes only the locally signed pending revision.
func ResumePublication(ctx context.Context, o *vault.Owner, stateFile string) error {
	var pending vault.Head
	err := vault.Load(stateFile+".pending", &pending)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return finishPending(ctx, o, stateFile, &pending, true)
}

// CheckPublishCheckpoint confirms the relay still has the exact signed revision
// the tablet expects. An initialized writer may have no baseline on either side.
func CheckPublishCheckpoint(ctx context.Context, o *vault.Owner) error {
	tip, err := getHead(ctx, &o.Access, 0)
	if err != nil {
		return err
	}
	if !sameHead(tip, o.Checkpoint) {
		return errors.New("relay head differs from tablet checkpoint; publication held")
	}
	return nil
}

func PublishWithRemovals(ctx context.Context, o *vault.Owner, stateFile, source string, removals []string) error {
	return PublishWithProgress(ctx, o, stateFile, source, removals, nil)
}

// PublishProgress counts native files and plaintext bytes verified against the relay.
// Signing becomes true after the encrypted manifest was read back successfully.
type PublishProgress struct {
	Files   int
	Bytes   int64
	Signing bool
}

func PublishWithProgress(ctx context.Context, o *vault.Owner, stateFile, source string, removals []string, report func(PublishProgress)) error {
	if err := ResumePublication(ctx, o, stateFile); err != nil {
		return err
	}
	if err := CheckPublishCheckpoint(ctx, o); err != nil {
		return err
	}
	tip := o.Checkpoint
	root, err := os.OpenRoot(source)
	if err != nil {
		return err
	}
	defer root.Close()
	items, err := inventory(ctx, root)
	if err != nil {
		return err
	}
	if err = checkNative(root, items); err != nil {
		return err
	}
	next := manifest{Version: 2, Epoch: o.Epoch, Entries: make([]entry, 0, len(items))}
	known := make(map[string]entry)
	var previous *manifest
	if tip != nil {
		previous, err = loadManifest(ctx, &o.Access, tip)
		if err != nil {
			return err
		}
		for _, e := range previous.Entries {
			known[e.Path] = e
		}
	}
	names := make(map[string]bool, len(items))
	for _, item := range items {
		names[item.name] = true
	}
	explicit := make(map[string]bool, len(removals))
	for _, p := range removals {
		if _, ok := known[p]; !ok || names[p] || explicit[p] {
			return errors.New("removal list must contain only exact missing entries from the previous revision")
		}
		explicit[p] = true
	}
	for p := range known {
		if !names[p] && !explicit[p] {
			return errors.New("entries missing from source; an exact removal list is required")
		}
	}
	buf := sourceBuffer(items)
	defer clear(buf)
	var progress PublishProgress
	var chunkVerified func(int64)
	if report != nil {
		chunkVerified = func(size int64) {
			progress.Bytes += size
			report(progress)
		}
	}
	fileVerified := func() {
		if report != nil {
			progress.Files++
			report(progress)
		}
	}
	// Unchanged plaintext still needs a complete ciphertext read-back before
	// signing. Verify small objects together; stream large chunks as usual.
	reused := newEntryBatch(&o.Access, func(e entry, chunks map[string][]byte) error {
		for i, id := range e.Chunks {
			if _, verified := chunks[id]; !verified {
				if err := verifyObject(ctx, &o.Access, id); err != nil {
					return err
				}
			}
			if chunkVerified != nil {
				chunkVerified(min(int64(chunkSize), e.Size-int64(i)*chunkSize))
			}
		}
		fileVerified()
		return nil
	})
	for _, item := range items {
		old := known[item.name]
		if old.Path != "" && old.Dir != item.info.IsDir() {
			return errors.New("source entry type changed; review the export")
		}
		if previous != nil && previous.Epoch != o.Epoch {
			old = entry{}
		}
		same, err := sourceMatches(ctx, root, item, buf, old)
		if err != nil {
			return err
		}
		if same {
			if err := reused.add(ctx, old); err != nil {
				return err
			}
			next.Entries = append(next.Entries, old)
			continue
		}
		e, err := uploadEntry(ctx, o, root, item, buf, chunkVerified)
		if err != nil {
			return err
		}
		next.Entries = append(next.Entries, e)
		if !e.Dir {
			fileVerified()
		}
	}
	if err := reused.flush(ctx); err != nil {
		return err
	}
	end, err := inventory(ctx, root)
	if err != nil {
		return err
	}
	if !equalInventory(items, end) {
		return errors.New("source inventory changed; retry from a stable export")
	}
	if previous != nil && next.Epoch == previous.Epoch && slices.EqualFunc(next.Entries, previous.Entries, func(a, b entry) bool {
		return a.Path == b.Path && a.Dir == b.Dir && a.Size == b.Size && a.Hash == b.Hash && slices.Equal(a.Chunks, b.Chunks)
	}) {
		return nil
	}
	if err = next.validate(); err != nil {
		return err
	}
	var signing func()
	if report != nil {
		signing = func() { progress.Signing = true; report(progress) }
	}
	return storeManifest(ctx, o, stateFile, &next, signing)
}

func storeManifest(ctx context.Context, o *vault.Owner, stateFile string, next *manifest, signing func()) error {
	tip := o.Checkpoint
	b, err := json.Marshal(next)
	if err != nil {
		return err
	}
	id, err := putVerified(ctx, o, "manifest", b)
	if err != nil {
		return err
	}
	var parent string
	sequence := uint64(1)
	if tip != nil {
		parent = tip.ID()
		sequence = tip.Sequence + 1
	}
	if signing != nil {
		signing()
	}
	h, err := o.Sign(sequence, parent, id)
	if err != nil {
		return err
	}
	if err = vault.Create(stateFile+".pending", &h); err != nil {
		return fmt.Errorf("could not journal revision: %w", err)
	}
	return finishPending(ctx, o, stateFile, &h, false)
}
