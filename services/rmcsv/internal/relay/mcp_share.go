package relay

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image/jpeg"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"rmcsv/internal/wire"
)

const (
	maxShareBytes   = 16 << 20
	maxShareBox     = maxShareBytes + 12 + 16
	maxShareRequest = ((maxShareBox+2)/3)*4 + 4096
)

// Only the explicitly shared, point-in-time catalog and selected page
// renders are accessible here. No key that can open a vault is accepted.
type chatSnapshot struct {
	Base      string         `json:"base"`
	Created   int64          `json:"created"`
	Documents []chatDocument `json:"documents"`
}
type chatDocument struct {
	ID        string     `json:"id"`
	Title     string     `json:"title"`
	Parent    string     `json:"parent"`
	Folder    string     `json:"folder"`
	Kind      string     `json:"kind"`
	Modified  *int64     `json:"modified"`
	Pinned    bool       `json:"pinned"`
	PageCount int        `json:"pageCount,omitempty"`
	Pages     []chatPage `json:"pages,omitempty"`
}
type chatPage struct {
	Number int    `json:"number"`
	JPEG   []byte `json:"jpeg"`
}

func (s *chatSnapshot) clearPages() {
	for _, doc := range s.Documents {
		for _, page := range doc.Pages {
			clear(page.JPEG)
		}
	}
}

func validDocumentID(s string) bool { return len(s) == 36 && uuid.Validate(s) == nil }

func (s *chatSnapshot) validate() error {
	base, err := base64.StdEncoding.Strict().DecodeString(s.Base)
	if err != nil || len(base) != 64 || len(s.Base) != 88 || s.Created <= 0 || s.Documents == nil || len(s.Documents) > 10000 {
		return errInvalid
	}
	docs := make(map[string]bool, len(s.Documents))
	count := 0
	for _, d := range s.Documents {
		if !validDocumentID(d.ID) || docs[d.ID] || d.Parent != "" && !validDocumentID(d.Parent) ||
			d.Title == "" || len(d.Title) > 4096 || len(d.Folder) > 65536 || d.PageCount < 0 {
			return errInvalid
		}
		docs[d.ID] = true
		switch d.Kind {
		case "folder":
			if len(d.Pages) != 0 || d.PageCount != 0 {
				return errInvalid
			}
		case "pdf", "notebook", "epub":
		default:
			return errInvalid
		}
		seen := map[int]bool{}
		for _, p := range d.Pages {
			count++
			if count > 60 || p.Number <= 0 || p.Number > d.PageCount || seen[p.Number] || len(p.JPEG) > 1<<20 {
				return errInvalid
			}
			config, err := jpeg.DecodeConfig(bytes.NewReader(p.JPEG))
			if err != nil || config.Width <= 0 || config.Height <= 0 || config.Width > 8192 || config.Height > 8192 || config.Width*config.Height > 8000000 {
				return errInvalid
			}
			seen[p.Number] = true
		}
	}
	return nil
}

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
	if !g.shared() || len(g.capability) != 32 || len(box) < 28 || len(box) > maxShareBox {
		return nil, errInvalid
	}
	h := sha256.New()
	h.Write([]byte("rmcsv/v2/chatgpt/snapshot-key"))
	h.Write(g.capability)
	key := h.Sum(nil)
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	aad := []byte("rmcsv/v2/chatgpt/snapshot/" + vault + "/" + g.Connection)
	plain, err := aead.Open(nil, box[:12], box[12:], aad)
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	var s chatSnapshot
	if decodeRecordBytes(plain, &s) != nil || s.validate() != nil {
		s.clearPages()
		return nil, errInvalid
	}
	return &s, nil
}

func (m *mcpService) snapshotPath(vault, id string) string {
	return filepath.Join(m.store.vaultDir(vault), "chatgpt-"+id+".share")
}

// Hold the vault stripe for storage changes. Publish the encrypted share
// before its reference so a failed update leaves the previous grant usable.
func (m *mcpService) saveGrant(vault string, g *mcpGrant, snapshot []byte) error {
	oldID := ""
	if len(snapshot) != 0 || !g.shared() {
		old, err := readSmall(m.grantPath(vault), 128<<10)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		var prev mcpGrant
		if json.Unmarshal(old, &prev) == nil && wire.ValidID(prev.SnapshotID) {
			oldID = prev.SnapshotID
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
	if oldID != "" && oldID != g.SnapshotID {
		return removeOptional(m.snapshotPath(vault, oldID))
	}
	return nil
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
	if json.Unmarshal(record, &g) == nil && wire.ValidID(g.SnapshotID) {
		return removeOptional(m.snapshotPath(vault, g.SnapshotID))
	}
	return nil
}
