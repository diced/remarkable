package wire

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image/jpeg"
	"io"
	"io/fs"
	"path"
	"regexp"
	"strings"

	"github.com/google/uuid"
)

const (
	// The writer advertises its file-selection rules outside the encrypted
	// snapshot. Older readers can still open the same snapshot format.
	MCPProjectionVersion = 1
	MCPProjectionHeader  = "X-Rmcsv-Projection"
	MaxMCPShareChunks    = 200000
	MaxMCPRepairBytes    = 7*MaxMCPShareChunks + 64 // six-digit indices and separators
	MaxMCPShareBytes     = 16 << 20
	MaxMCPShareBox       = MaxMCPShareBytes + 12 + 16
	MaxMCPShareRequest   = ((MaxMCPShareBox+2)/3)*4 + 4096
)

// MCPRepair is a 200 response to an uncommitted All refresh. Each entry
// indexes the writer's Keep list. Only a 204 confirms publication.
type MCPRepair struct {
	Missing []int `json:"missing"`
}

// MCPRefresh is exchanged only with the tablet writer. Head and SnapshotID
// identify the signed revision and the encrypted selection being replaced.
type MCPRefresh struct {
	// GET-only hints about whether the previous All inventory can be reused.
	// Neither field grants access to any document.
	Projection    int      `json:"projection,omitempty"`
	Rebuild       bool     `json:"rebuild,omitempty"`
	InkReset      string   `json:"inkReset,omitempty"`
	InkGeneration string   `json:"inkGeneration,omitempty"`
	Connection    string   `json:"connection"`
	Mode          string   `json:"mode"`
	Expires       int64    `json:"expires"`
	Head          string   `json:"head"`
	SnapshotID    string   `json:"snapshotID"`
	Snapshot      []byte   `json:"snapshot"`
	AutoProof     string   `json:"autoProof"`
	All           bool     `json:"all,omitempty"`
	Keep          []string `json:"keep,omitempty"`
}

var errInvalidShare = errors.New("invalid ChatGPT share")
var mcpPageID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,120}$`)

// MCPSnapshot indexes a separately encrypted share. It contains selected
// page images or references to complete shared files, never a vault key.
type MCPSnapshot struct {
	InkReset  string        `json:"inkReset,omitempty"`
	All       bool          `json:"all,omitempty"`
	Ready     bool          `json:"ready,omitempty"`
	Base      string        `json:"base"`
	Created   int64         `json:"created"`
	Documents []MCPDocument `json:"documents"`
}
type MCPDocument struct {
	// Tablet-local transfer hint. Only the derived version tag is serialized.
	CorrectedInkOrder bool      `json:"-"`
	OCRVersion        string    `json:"ocrVersion,omitempty"`
	Files             []MCPFile `json:"files,omitempty"`
	ID                string    `json:"id"`
	Title             string    `json:"title"`
	Parent            string    `json:"parent"`
	Folder            string    `json:"folder"`
	Kind              string    `json:"kind"`
	Modified          *int64    `json:"modified"`
	Pinned            bool      `json:"pinned"`
	PageCount         int       `json:"pageCount,omitempty"`
	Pages             []MCPPage `json:"pages,omitempty"`
}

// MCPOCRPage holds only the portable text of an authenticated desktop
// recognition record. Page numbers exposed by MCP are one-based.
type MCPOCRPage struct {
	Number       int      `json:"number"`
	Text         string   `json:"text"`
	Alternatives []string `json:"alternatives,omitempty"`
	Confidence   float64  `json:"confidence,omitempty"`
}

// MCPFile is a reference to a separately encrypted copy. It never contains
// an epoch key or a key for any object in the private backup.
type MCPFile struct {
	Path   string   `json:"path"`
	Size   int64    `json:"size"`
	Hash   string   `json:"hash"`
	Chunks []string `json:"chunks"`
}
type MCPPage struct {
	ID       string `json:"id,omitempty"`
	Captured int64  `json:"captured,omitempty"`
	Preview  bool   `json:"preview,omitempty"`
	Version  string `json:"version,omitempty"`
	Number   int    `json:"number"`
	JPEG     []byte `json:"jpeg"`
}

func ValidMCPFile(id, name string) bool {
	if !fs.ValidPath(name) || strings.ContainsAny(name, "\\\x00\r\n") || len(name) > 4096 {
		return false
	}
	switch name {
	case id + ".content", id + ".pagedata", id + ".pdf", id + ".epub", id + ".ocr":
		return true
	}
	if strings.HasPrefix(name, id+"/") {
		for part := range strings.SplitSeq(name, "/") {
			if strings.HasPrefix(part, ".") || part == "cache" || part == "local" || part == "thumbnails" {
				return false
			}
		}
		switch strings.ToLower(path.Ext(name)) {
		case ".rm", ".png", ".jpg", ".jpeg", ".webp", ".template":
			return true
		}
	}
	return false
}

func (s *MCPSnapshot) ClearPages() {
	for _, doc := range s.Documents {
		for _, page := range doc.Pages {
			clear(page.JPEG)
		}
	}
}

func validDocumentID(s string) bool { return len(s) == 36 && uuid.Validate(s) == nil }

func (s *MCPSnapshot) Validate() error {
	if s.InkReset != "" && (!s.All || !ValidID(s.InkReset)) {
		return errInvalidShare
	}
	base, err := base64.StdEncoding.Strict().DecodeString(s.Base)
	if err != nil || len(base) != 64 || len(s.Base) != 88 || s.Created <= 0 || s.Documents == nil || len(s.Documents) > 10000 || s.Ready && !s.All {
		return errInvalidShare
	}
	docs := make(map[string]bool, len(s.Documents))
	count := 0
	for _, d := range s.Documents {
		if d.OCRVersion != "" && (!s.Ready || !ValidID(d.OCRVersion) || (d.Kind != "notebook" && d.Kind != "pdf")) {
			return errInvalidShare
		}
		if !validDocumentID(d.ID) || docs[d.ID] || d.Parent != "" && !validDocumentID(d.Parent) ||
			d.Title == "" || len(d.Title) > 4096 || len(d.Folder) > 65536 || d.PageCount < 0 {
			return errInvalidShare
		}
		docs[d.ID] = true
		if s.All && len(d.Pages) != 0 || (!s.Ready || d.Kind == "folder") && len(d.Files) != 0 {
			return errInvalidShare
		}
		for _, f := range d.Files {
			if !ValidID(f.Hash) || f.Size < 0 || f.Size > 1<<40 || int64(len(f.Chunks)) != (f.Size+(1<<20)-1)>>20 || !ValidMCPFile(d.ID, f.Path) {
				return errInvalidShare
			}
			for _, chunk := range f.Chunks {
				if !ValidID(chunk) {
					return errInvalidShare
				}
			}
		}
		switch d.Kind {
		case "folder":
			if len(d.Pages) != 0 || d.PageCount != 0 {
				return errInvalidShare
			}
		case "pdf", "notebook", "epub":
		default:
			return errInvalidShare
		}
		seen := map[int]bool{}
		for _, p := range d.Pages {
			count++
			if p.ID != "" && !mcpPageID.MatchString(p.ID) || p.Version != "" && !ValidID(p.Version) || p.Captured < 0 {
				return errInvalidShare
			}
			if count > 60 || p.Number <= 0 || p.Number > d.PageCount || seen[p.Number] || len(p.JPEG) > 1<<20 {
				return errInvalidShare
			}
			config, err := jpeg.DecodeConfig(bytes.NewReader(p.JPEG))
			if err != nil || config.Width <= 0 || config.Height <= 0 || config.Width > 8192 || config.Height > 8192 || config.Width*config.Height > 8000000 {
				return errInvalidShare
			}
			seen[p.Number] = true
		}
	}
	return nil
}

// The key for this copy is distinct from the vault and from the
// endpoint-only permission to renew the copy on subsequent tablet syncs.
func mcpSnapshotBox(vault, connection string, capability []byte) (cipher.AEAD, []byte, error) {
	return mcpBox(vault, connection, capability, "snapshot")
}

func mcpBox(vault, connection string, capability []byte, purpose string) (cipher.AEAD, []byte, error) {
	if len(capability) != 32 || !ValidID(vault) || !ValidID(connection) {
		return nil, nil, errInvalidShare
	}
	h := sha256.New()
	h.Write([]byte("rmcsv/v2/chatgpt/" + purpose + "-key"))
	h.Write(capability)
	key := h.Sum(nil)
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	return aead, []byte("rmcsv/v2/chatgpt/" + purpose + "/" + vault + "/" + connection), err
}

// Bind a derivative copy to the connection and the file digest in its
// authenticated catalog. Only the tablet opens the private backup objects.
func MCPFileBox(vault, connection string, capability []byte, hash string) (cipher.AEAD, []byte, error) {
	if !ValidID(hash) {
		return nil, nil, errInvalidShare
	}
	box, aad, err := mcpBox(vault, connection, capability, "file")
	return box, append(aad, "/"+hash...), err
}

func OpenMCPSnapshot(vault, connection string, capability, box []byte) (*MCPSnapshot, error) {
	if len(box) < 28 || len(box) > MaxMCPShareBox {
		return nil, errInvalidShare
	}
	aead, aad, err := mcpSnapshotBox(vault, connection, capability)
	if err != nil {
		return nil, err
	}
	plain, err := aead.Open(nil, nil, box, aad)
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	var s MCPSnapshot
	d := json.NewDecoder(bytes.NewReader(plain))
	d.DisallowUnknownFields()
	if d.Decode(&s) != nil || d.Decode(new(any)) != io.EOF || s.Validate() != nil {
		s.ClearPages()
		return nil, errInvalidShare
	}
	return &s, nil
}

func (s *MCPSnapshot) Seal(vault, connection string, capability []byte) ([]byte, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	aead, aad, err := mcpSnapshotBox(vault, connection, capability)
	if err != nil {
		return nil, err
	}
	plain, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	if len(plain) > MaxMCPShareBytes {
		return nil, errInvalidShare
	}
	return aead.Seal(nil, nil, plain, aad), nil
}
