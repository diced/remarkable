package relay

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"rmcsv/internal/wire"
)

type mcpProgress struct {
	Chunks, Bytes, UpdatedMS int64
}

// Only the tablet can authenticate the proof for this encrypted snapshot.
func (g mcpGrant) autoRefresh() bool {
	return g.shared() && wire.ValidID(g.AutoProof)
}

func (g mcpGrant) canRecheck() bool {
	return g.All && g.AutoHead != "" && g.autoRefresh()
}

func (g mcpGrant) needsInventory() bool {
	return g.AutoInk == "" || g.AutoProjection != wire.MCPProjectionVersion
}

func (m *mcpService) tabletRefresh(w http.ResponseWriter, r *http.Request, vault, suffix string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if !wire.ValidID(vault) || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.NotFound(w, r)
		return
	}
	if suffix != "" && r.Method != http.MethodPut {
		methodError(w, "PUT")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPut {
		methodError(w, "GET, PUT")
		return
	}
	if err := m.store.authorized(vault, bearer(r), true); err != nil {
		respondError(w, err)
		return
	}
	if len(r.Header.Values("Origin")) != 0 || len(r.Header.Values("Sec-Fetch-Site")) != 0 {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	uploads := m.uploads
	if suffix != "" {
		uploads = m.store.uploads
	}
	select {
	case uploads <- struct{}{}:
		defer func() { <-uploads }()
	default:
		http.Error(w, "Busy", http.StatusTooManyRequests)
		return
	}
	if suffix != "" {
		connection, id, _ := strings.Cut(suffix[1:], "/")
		if !wire.ValidID(connection) || !wire.ValidID(id) {
			http.NotFound(w, r)
			return
		}
		if err := m.putMCPChunk(vault, connection, id, r); err != nil {
			respondError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var update *wire.MCPRefresh
	if r.Method == http.MethodPut {
		update = new(wire.MCPRefresh)
		if err := decodeRecord(r.Body, maxShareRequest+(14<<20), update); err != nil {
			respondError(w, err)
			return
		}
		if !wire.ValidID(update.AutoProof) || !wire.ValidID(update.Connection) || len(update.Snapshot) < 28 ||
			len(update.Snapshot) > maxShareBox || len(update.Keep) > wire.MaxMCPShareChunks || (!update.All && len(update.Keep) != 0) {
			respondError(w, errInvalid)
			return
		}
	}
	projection := 0
	if r.Header.Get(wire.MCPProjectionHeader) == strconv.Itoa(wire.MCPProjectionVersion) {
		projection = wire.MCPProjectionVersion
	}
	reply, err := m.refreshSnapshot(r.Context(), vault, update, projection)
	if err != nil {
		respondError(w, err)
		return
	}
	if reply == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	replyJSON(w, http.StatusOK, reply)
}

// Compare and replace under the same lock as browser edits, OAuth rotation
// and signed head commits. Neither reading nor sending the HTTP body holds it.
// GET can return an MCPRefresh. PUT returns an MCPRepair only when the
// requested share is still current but a referenced copy is absent.
func (m *mcpService) refreshSnapshot(ctx context.Context, vault string, update *wire.MCPRefresh, projection int) (any, error) {
	var stale []string
	var missing []int
	if update != nil && update.All {
		verify, err := m.beginChunkInventory(vault, update)
		if err != nil {
			return nil, err
		}
		defer m.refreshing.Delete(vault)
		stale, missing, err = m.unusedMCPChunks(ctx, vault, update.Connection, update.Keep, verify)
		if err != nil {
			return nil, err
		}
	}
	mu := m.store.stripe(vault)
	mu.Lock()
	defer mu.Unlock()
	g, err := m.loadGrant(vault)
	if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, errUnauthorized) {
		return nil, err
	}
	if err != nil || !g.autoRefresh() {
		if update != nil {
			return nil, errConflict
		}
		return nil, nil
	}
	head, err := m.store.latestLocked(vault)
	if err != nil {
		return nil, err
	}
	if head.Vault != vault || head.Verify() != nil {
		return nil, errDamaged
	}
	id := head.ID()
	var ink, reset, generation string
	rebuild := false
	if g.All {
		reset = m.inkReset(vault)
		if reset != "" && !wire.ValidID(reset) {
			return nil, errDamaged
		}
		ink = m.inkGeneration(vault)
		generation = ink
		if projection != 0 {
			// A manual refresh keeps the last ready snapshot online and
			// rotates AutoSelection. Fence any work already in flight even
			// when neither the snapshot ID nor the OCR index has changed.
			generation = tokenHash("projection:" + strconv.Itoa(projection) + ":" + g.AutoSelection + ":" + ink)
			rebuild = g.AutoProjection != projection || g.AutoInk == ""
		}
	}
	current := !rebuild && g.AutoHead == id && (!g.All || g.AutoInk == ink)
	if update != nil {
		// Older tablets do not echo an ink generation and never send an
		// OCR derivative. Updated tablets must still have the exact index
		// they observed before fetching or reusing encrypted OCR chunks.
		if update.Head != id || current || update.Connection != g.Connection || update.All != g.All ||
			((projection != 0 || update.InkGeneration != "") && (update.InkGeneration != generation || update.InkReset != reset)) ||
			update.Mode != g.Mode || update.Expires != g.expires() || update.SnapshotID != g.SnapshotID {
			return nil, errConflict
		}
		if len(missing) != 0 {
			if projection == 0 {
				return nil, errConflict
			}
			return wire.MCPRepair{Missing: missing}, nil
		}
		g.AutoProof, g.AutoHead, g.AutoInk = update.AutoProof, id, ink
		g.AutoProjection = projection
		if err := m.saveGrant(vault, &g, update.Snapshot); err != nil {
			return nil, err
		}
		dir := m.mcpChunkDir(vault, g.Connection)
		for i, chunk := range stale {
			if i > 0 && i%64 == 0 {
				// Let unrelated writes through. A new selection or disconnect
				// ends the old publication's right to collect these files.
				mu.Unlock()
				mu.Lock()
				active, err := m.loadGrant(vault)
				if err != nil || active.SnapshotID != g.SnapshotID || !active.All || active.Connection != g.Connection {
					break
				}
			}
			if err := removeOptional(filepath.Join(dir, chunk)); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}
	if current {
		return nil, nil
	}
	box, err := readSmall(m.snapshotPath(vault, g.SnapshotID), maxShareBox)
	if err != nil {
		return nil, err
	}
	if len(box) < 28 {
		return nil, errDamaged
	}
	return &wire.MCPRefresh{
		Projection:    projection,
		Rebuild:       rebuild,
		InkReset:      reset,
		InkGeneration: generation,
		Connection:    g.Connection, Mode: g.Mode, Expires: g.expires(), Head: id, All: g.All,
		SnapshotID: g.SnapshotID, Snapshot: box, AutoProof: g.AutoProof,
	}, nil
}

const maxMCPChunk = (1 << 20) + 12 + 16

// Shared files use their own encryption and lifetime. Keep their ciphertext
// out of the vault's immutable object tree and normal reader endpoints.
func (m *mcpService) mcpChunkDir(vault, connection string) string {
	return filepath.Join(m.store.vaultDir(vault), "chatgpt-"+connection+".chunks")
}

// Wait for in-flight chunk writes, then keep the inventory stable until the
// final CAS and pruning finish. The directory scan itself holds no vault lock.
func (m *mcpService) beginChunkInventory(vault string, update *wire.MCPRefresh) (bool, error) {
	mu := m.store.stripe(vault)
	mu.Lock()
	defer mu.Unlock()
	g, err := m.loadGrant(vault)
	if err != nil || !g.All || g.Connection != update.Connection || g.SnapshotID != update.SnapshotID {
		return false, errConflict
	}
	if _, busy := m.refreshing.LoadOrStore(vault, true); busy {
		return false, errConflict
	}
	// A manual refresh or a verified read failure clears AutoInk on a
	// ready share. Ordinary revisions and OCR changes need only filenames.
	return g.AutoHead != "" && g.AutoInk == "", nil
}

// Enumerate only regular, content-addressed files. Nothing is removed before
// the tablet's references are complete and its new snapshot is committed.
func (m *mcpService) unusedMCPChunks(ctx context.Context, vault, connection string, keep []string, verify bool) ([]string, []int, error) {
	missing := make(map[string]bool, len(keep))
	for _, id := range keep {
		if !wire.ValidID(id) || missing[id] {
			return nil, nil, errInvalid
		}
		missing[id] = true
	}
	dir, err := os.Open(m.mcpChunkDir(vault, connection))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, err
	}
	var stale []string
	if dir != nil {
		defer dir.Close()
		var buf []byte
		for {
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			files, err := dir.ReadDir(512)
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, nil, err
			}
			for _, file := range files {
				id := file.Name()
				if !wire.ValidID(id) || !file.Type().IsRegular() {
					continue
				}
				if !missing[id] {
					stale = append(stale, id)
					continue
				}
				if verify {
					if err := ctx.Err(); err != nil {
						return nil, nil, err
					}
					if buf == nil {
						buf = make([]byte, maxMCPChunk+1)
					}
					_, err := m.readMCPChunk(vault, connection, id, buf)
					if errors.Is(err, errDamaged) || errors.Is(err, fs.ErrNotExist) {
						continue // Request a fresh sealed copy before any publication.
					}
					if err != nil {
						return nil, nil, err
					}
				}
				delete(missing, id)
			}
		}
	}
	if len(missing) != 0 {
		indices := make([]int, 0, len(missing))
		for i, id := range keep {
			if missing[id] {
				indices = append(indices, i)
			}
		}
		return nil, indices, nil
	}
	return stale, nil, nil
}

func matchesMCPChunk(id string, data []byte) bool {
	sum := sha256.Sum256(data)
	return len(data) >= 28 && hex.EncodeToString(sum[:]) == id
}

// The caller may reuse a private buffer across a file or an inventory.
// Reserve one extra byte to detect trailing data before checking the digest.
func (m *mcpService) readMCPChunk(vault, connection, id string, buf []byte) ([]byte, error) {
	if !wire.ValidID(vault) || !wire.ValidID(connection) || !wire.ValidID(id) {
		return nil, errInvalid
	}
	f, err := os.Open(filepath.Join(m.mcpChunkDir(vault, connection), id))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if buf == nil {
		// Upload deduplication normally finds no file. Allocate only on a hit.
		info, err := f.Stat()
		if err != nil {
			return nil, err
		}
		if info.Size() < 28 || info.Size() > maxMCPChunk {
			return nil, errDamaged
		}
		buf = make([]byte, info.Size()+1)
	}
	n, err := io.ReadFull(f, buf)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return nil, err
	}
	if n == len(buf) || n > maxMCPChunk || !matchesMCPChunk(id, buf[:n]) {
		return nil, errDamaged
	}
	return buf[:n], nil
}

// Only an authenticated published view can request repair. A missing upload
// during deduplication, stale view or unrelated I/O error must not wake sync.
func (m *mcpService) readPublishedMCPChunk(s *sharedView, id string, buf []byte) ([]byte, error) {
	data, err := m.readMCPChunk(s.vault, s.grant.Connection, id, buf)
	if err == nil || (!errors.Is(err, errDamaged) && !errors.Is(err, fs.ErrNotExist)) ||
		s.chatSnapshot == nil || !s.All || !s.Ready || s.grant.AutoProjection != wire.MCPProjectionVersion {
		return data, err
	}
	referenced := slices.ContainsFunc(s.Documents, func(d chatDocument) bool {
		return slices.ContainsFunc(d.Files, func(f wire.MCPFile) bool { return slices.Contains(f.Chunks, id) })
	})
	if !referenced {
		return nil, err
	}
	mu := m.store.stripe(s.vault)
	mu.Lock()
	defer mu.Unlock()
	g, failure := m.loadGrant(s.vault)
	if failure != nil || !g.All || !g.autoRefresh() || g.AutoHead == "" || g.AutoInk == "" ||
		g.Connection != s.grant.Connection || g.SnapshotID != s.grant.SnapshotID ||
		g.AccessHash != s.grant.AccessHash || !g.AccessUntil.After(time.Now()) ||
		m.inkReset(s.vault) != s.inkReset {
		return nil, err
	}
	// Keep the prior snapshot and proof available. Clearing AutoInk coalesces
	// later failures into this one request until the writer commits a repair.
	g.AutoInk, g.AutoSelection = "", randomID()
	if m.saveGrant(s.vault, &g, nil) == nil {
		m.store.wakeProposalWatcher(s.vault)
	}
	return nil, err
}

func (m *mcpService) putMCPChunk(vault, connection, id string, r *http.Request) error {
	if r.ContentLength > maxMCPChunk {
		return errTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, maxMCPChunk+1))
	if err != nil {
		return err
	}
	if len(data) > maxMCPChunk {
		return errTooLarge
	}
	if !matchesMCPChunk(id, data) {
		return errInvalid
	}
	mu := m.store.stripe(vault)
	mu.Lock()
	defer mu.Unlock()
	g, err := m.loadGrant(vault)
	if err != nil || !g.All || !g.autoRefresh() || g.Connection != connection {
		return errConflict
	}
	if _, busy := m.refreshing.Load(vault); busy {
		return errConflict
	}
	dir := m.mcpChunkDir(vault, connection)
	previous, err := m.readMCPChunk(vault, connection, id, nil)
	if err == nil {
		if !bytes.Equal(previous, data) {
			return errConflict
		}
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Mkdir(dir, 0700); err == nil {
		if err := syncDir(filepath.Dir(dir)); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrExist) {
		return err
	}
	if err := writeAtomic(filepath.Join(dir, id), data); err != nil {
		return err
	}
	value, _ := m.progress.Load(vault)
	progress, _ := value.(mcpProgress)
	progress.Chunks++
	progress.Bytes += int64(len(data))
	progress.UpdatedMS = time.Now().UnixMilli()
	m.progress.Store(vault, progress)
	return nil
}
