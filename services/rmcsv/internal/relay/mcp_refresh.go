package relay

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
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
			len(update.Snapshot) > maxShareBox || len(update.Keep) > 200000 || (!update.All && len(update.Keep) != 0) {
			respondError(w, errInvalid)
			return
		}
	}
	share, err := m.refreshSnapshot(vault, update)
	if err != nil {
		respondError(w, err)
		return
	}
	if share == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	replyJSON(w, http.StatusOK, share)
}

// Compare and replace under the same lock as browser edits, OAuth rotation
// and signed head commits. Neither reading nor sending the HTTP body holds it.
func (m *mcpService) refreshSnapshot(vault string, update *wire.MCPRefresh) (*wire.MCPRefresh, error) {
	var stale []string
	if update != nil && update.All {
		if err := m.beginChunkInventory(vault, update); err != nil {
			return nil, err
		}
		defer m.refreshing.Delete(vault)
		var err error
		stale, err = m.unusedMCPChunks(vault, update.Connection, update.Keep)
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
	var ink, reset string
	if g.All {
		reset = m.inkReset(vault)
		if reset != "" && !wire.ValidID(reset) {
			return nil, errDamaged
		}
		ink = m.inkGeneration(vault)
	}
	current := g.AutoHead == id && (!g.All || g.AutoInk == ink)
	if update != nil {
		// Older tablets do not echo an ink generation and never send an
		// OCR derivative. Updated tablets must still have the exact index
		// they observed before fetching or reusing encrypted OCR chunks.
		if update.Head != id || current || update.Connection != g.Connection || update.All != g.All ||
			(update.InkGeneration != "" && (update.InkGeneration != ink || update.InkReset != reset)) ||
			update.Mode != g.Mode || update.Expires != g.expires() || update.SnapshotID != g.SnapshotID {
			return nil, errConflict
		}
		g.AutoProof, g.AutoHead, g.AutoInk = update.AutoProof, id, ink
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
		InkReset:      reset,
		InkGeneration: ink,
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
func (m *mcpService) beginChunkInventory(vault string, update *wire.MCPRefresh) error {
	mu := m.store.stripe(vault)
	mu.Lock()
	defer mu.Unlock()
	g, err := m.loadGrant(vault)
	if err != nil || !g.All || g.Connection != update.Connection || g.SnapshotID != update.SnapshotID {
		return errConflict
	}
	if _, busy := m.refreshing.LoadOrStore(vault, true); busy {
		return errConflict
	}
	return nil
}

// Enumerate only regular, content-addressed files. Nothing is removed before
// the tablet's references are complete and its new snapshot is committed.
func (m *mcpService) unusedMCPChunks(vault, connection string, keep []string) ([]string, error) {
	missing := make(map[string]bool, len(keep))
	for _, id := range keep {
		if !wire.ValidID(id) || missing[id] {
			return nil, errInvalid
		}
		missing[id] = true
	}
	dir, err := os.Open(m.mcpChunkDir(vault, connection))
	if errors.Is(err, fs.ErrNotExist) {
		if len(keep) != 0 {
			return nil, errConflict
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	var stale []string
	for {
		files, err := dir.ReadDir(512)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		for _, file := range files {
			id := file.Name()
			if !wire.ValidID(id) || !file.Type().IsRegular() {
				continue
			}
			if missing[id] {
				delete(missing, id)
			} else {
				stale = append(stale, id)
			}
		}
	}
	if len(missing) != 0 {
		return nil, errConflict
	}
	return stale, nil
}

func matchesMCPChunk(id string, data []byte) bool {
	sum := sha256.Sum256(data)
	return len(data) >= 28 && hex.EncodeToString(sum[:]) == id
}

func (m *mcpService) readMCPChunk(vault, connection, id string) ([]byte, error) {
	if !wire.ValidID(vault) || !wire.ValidID(connection) || !wire.ValidID(id) {
		return nil, errInvalid
	}
	data, err := readSmall(filepath.Join(m.mcpChunkDir(vault, connection), id), maxMCPChunk)
	if err != nil {
		return nil, err
	}
	if !matchesMCPChunk(id, data) {
		return nil, errDamaged
	}
	return data, nil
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
	previous, err := m.readMCPChunk(vault, connection, id)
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
