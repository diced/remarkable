package relay

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"rmcsv/internal/wire"
)

const (
	maxShareBox     = wire.MaxMCPShareBox
	maxShareRequest = wire.MaxMCPShareRequest
)

type chatSnapshot = wire.MCPSnapshot
type chatDocument = wire.MCPDocument
type chatPage = wire.MCPPage

func validDocumentID(s string) bool { return len(s) == 36 && uuid.Validate(s) == nil }

func (g mcpGrant) mode() string {
	if g.Mode == "" {
		return "pdf"
	} // legacy grant
	return g.Mode
}
func (g mcpGrant) scope() string {
	if g.mode() == "pdf" {
		return uploadScope
	}
	return connectScope
}
func (g mcpGrant) shared() bool { return g.Mode == "catalog" || g.Mode == "organize" }
func (g mcpGrant) expires() int64 {
	if g.RefreshUntil.IsZero() {
		return 0
	}
	return g.RefreshUntil.Unix()
}

// Persist two encrypted copies of this connection's limited capability,
// each wrapped by a different random OAuth credential. Rotation replaces
// both. A copy of the server volume has neither unwrapping credential.
func (g mcpGrant) tokenBox(token string) (cipher.AEAD, []byte, error) {
	vault, secret, _ := strings.Cut(token, ".")
	key, err := wire.DecodeID(secret)
	if err != nil {
		return nil, nil, errInvalid
	}
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	aad := []byte(strings.Join([]string{"rmcsv/v2/chatgpt/grant", vault, g.Resource, g.Connection, g.Mode, g.Recipient, strconv.FormatInt(g.expires(), 10)}, "\x00"))
	return aead, aad, err
}
func (g mcpGrant) wrapCapability(token string) ([]byte, error) {
	if !g.shared() {
		return nil, nil
	}
	if len(g.capability) != 32 {
		return nil, errInvalid
	}
	box, aad, err := g.tokenBox(token)
	if err != nil {
		return nil, err
	}
	return box.Seal(nil, nil, g.capability, aad), nil
}
func (g *mcpGrant) unwrapCapability(token string, wrapped []byte) error {
	if !g.shared() {
		return nil
	}
	box, aad, err := g.tokenBox(token)
	if err != nil {
		return err
	}
	key, err := box.Open(nil, nil, wrapped, aad)
	if err != nil || len(key) != 32 {
		return errUnauthorized
	}
	g.capability = key
	return nil
}

func (g mcpGrant) openSnapshot(vault string, box []byte) (*chatSnapshot, error) {
	if !g.shared() {
		return nil, errInvalid
	}
	snapshot, err := wire.OpenMCPSnapshot(vault, g.Connection, g.capability, box)
	if err != nil {
		return nil, err
	}
	if snapshot.All != g.All {
		snapshot.ClearPages()
		return nil, errInvalid
	}
	return snapshot, nil
}

func (m *mcpService) snapshotPath(vault, id string) string {
	return filepath.Join(m.store.vaultDir(vault), "chatgpt-"+id+".share")
}

// Hold the vault stripe for storage changes. Publish the encrypted share
// before its reference so a failed update leaves the previous grant usable.
func (m *mcpService) saveGrant(vault string, g *mcpGrant, snapshot []byte) error {
	var prev mcpGrant
	if len(snapshot) != 0 || !g.shared() {
		old, err := readSmall(m.grantPath(vault), 128<<10)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if json.Unmarshal(old, &prev) != nil {
			prev = mcpGrant{}
		}
	}
	// Browser approval and manual selection changes reset AutoHead. Tablet
	// refreshes and OAuth rotation must never trigger another refresh.
	manual := len(snapshot) != 0 && g.AutoHead == ""
	if manual {
		g.AutoSelection = ""
		if g.autoRefresh() {
			g.AutoSelection = randomID()
		}
	}
	if len(snapshot) != 0 {
		if !g.shared() || len(snapshot) > maxShareBox || len(snapshot) < 28 {
			return errInvalid
		}
		g.SnapshotID = randomID()
		g.Updated = time.Now().UnixMilli()
		if err := writeAtomic(m.snapshotPath(vault, g.SnapshotID), snapshot); err != nil {
			return err
		}
	}
	b, err := json.Marshal(g)
	if err != nil {
		return err
	}
	if err := writeAtomic(m.grantPath(vault), b); err != nil {
		return err
	}
	if manual && (g.autoRefresh() || prev.autoRefresh()) {
		m.store.wakeTablet(vault)
	}
	if len(snapshot) != 0 || !g.shared() {
		m.progress.Delete(vault)
		m.exports.forget(vault)
		if manual || !g.shared() {
			m.cache.forget(vault)
		}
	}
	return m.retireShare(vault, prev, *g)
}

// All callers hold the vault stripe. A chunk upload cannot recreate the
// previous connection's directory after it has been removed.
func (m *mcpService) retireShare(vault string, prev, current mcpGrant) error {
	var err error
	if wire.ValidID(prev.SnapshotID) && prev.SnapshotID != current.SnapshotID {
		err = removeOptional(m.snapshotPath(vault, prev.SnapshotID))
	}
	if prev.All && wire.ValidID(prev.Connection) && (!current.All || prev.Connection != current.Connection) {
		err = errors.Join(err, os.RemoveAll(m.mcpChunkDir(vault, prev.Connection)))
	}
	return err
}

func (m *mcpService) revokeGrant(vault string) error {
	var g mcpGrant
	record, err := readSmall(m.grantPath(vault), 128<<10)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := removeOptional(m.grantPath(vault)); err != nil {
		return err
	}
	m.cache.forget(vault)
	m.exports.forget(vault)
	m.progress.Delete(vault)
	if json.Unmarshal(record, &g) == nil {
		return m.retireShare(vault, g, mcpGrant{})
	}
	return nil
}
