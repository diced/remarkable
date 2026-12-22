package library

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/hpke"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

// Anyone with the public recipient can create an envelope. Existing-item
// changes additionally require a capability granted by the signed-in reader.
func openMCPChange(o *vault.Owner, id string, box []byte) ([]byte, error) {
	seed, err := hkdf.Key(sha256.New, o.Key, []byte(o.Vault), "rmcsv/v2/mcp-recipient", 32)
	if err != nil {
		return nil, err
	}
	defer clear(seed)
	private, err := hpke.DHKEM(ecdh.X25519()).NewPrivateKey(seed)
	if err != nil {
		return nil, err
	}
	plain, err := hpke.Open(private, hpke.HKDFSHA256(), hpke.AES256GCM(), wire.MCPContext(o.Vault, id, false), box)
	if err != nil || !validMCPChange(o, id, plain) {
		clear(plain)
		return nil, ErrInvalidProposal
	}
	return plain, nil
}

// Reject duplicate keys, wrong casing and nulls. encoding/json otherwise
// permits the tablet and the web reader to interpret an edit differently.
func mcpFields(raw []byte) map[string]json.RawMessage {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return nil
	}
	fields := make(map[string]json.RawMessage)
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		var value json.RawMessage
		if err != nil || !ok || fields[name] != nil || d.Decode(&value) != nil || bytes.Equal(value, []byte("null")) {
			return nil
		}
		fields[name] = value
	}
	return fields
}

func exactFields(fields map[string]json.RawMessage, names ...string) bool {
	if len(fields) != len(names) {
		return false
	}
	for _, name := range names {
		if fields[name] == nil {
			return false
		}
	}
	return true
}

func validMCPChange(o *vault.Owner, id string, plain []byte) bool {
	if len(plain) < 4 {
		return false
	}
	n := int(binary.BigEndian.Uint32(plain))
	if n <= 0 || n > wire.MaxProposalHeader || n > len(plain)-4 {
		return false
	}
	header, payload := plain[4:4+n], plain[4+n:]
	var p struct {
		Version       int                   `json:"version"`
		Base          string                `json:"base"`
		Action        string                `json:"action"`
		Name          string                `json:"name"`
		Parent        string                `json:"parent"`
		Folder        string                `json:"folder"`
		Format        string                `json:"format"`
		Created       int64                 `json:"created"`
		Document      string                `json:"document"`
		Favorite      *bool                 `json:"favorite"`
		Authorization wire.MCPAuthorization `json:"authorization"`
	}
	fields := mcpFields(header)
	if fields == nil || json.Unmarshal(header, &p) != nil || p.Version != 1 || p.Created < 0 || p.Created > 8640000000000000 {
		return false
	}
	sig, err := base64.StdEncoding.DecodeString(p.Base)
	if err != nil || len(sig) != ed25519.SignatureSize || base64.StdEncoding.EncodeToString(sig) != p.Base {
		return false
	}
	if fields["version"] == nil || fields["base"] == nil || fields["action"] == nil {
		return false
	}
	for _, k := range []string{"version", "base", "action", "created"} {
		delete(fields, k)
	}
	if p.Action == "upload" || p.Action == "folder" {
		delete(fields, "folder")
		if p.Parent != "" || !wire.ValidMCPFolder(p.Folder) || !wire.ValidChangeTitle(p.Name) {
			return false
		}
		if p.Action == "folder" {
			return exactFields(fields, "name", "parent") && len(payload) == 0
		}
		return exactFields(fields, "name", "parent", "format") && len(payload) <= wire.MaxProposalFile &&
			((p.Format == "pdf" && wire.HasPDFMarkers(payload)) || (p.Format == "epub" && wire.ValidEPUB(payload)))
	}
	if len(payload) != 0 || !nativeID.MatchString(p.Document) {
		return false
	}
	switch p.Action {
	case "move":
		if !exactFields(fields, "document", "parent", "authorization") || (p.Parent != "" && !nativeID.MatchString(p.Parent)) {
			return false
		}
	case "rename":
		if !exactFields(fields, "document", "name", "authorization") || !wire.ValidChangeTitle(p.Name) {
			return false
		}
	case "favorite":
		if !exactFields(fields, "document", "favorite", "authorization") || p.Favorite == nil {
			return false
		}
	default:
		return false
	}
	a := p.Authorization
	if !exactFields(mcpFields(fields["authorization"]), "connection", "expires", "mac") ||
		!wire.ValidID(a.Connection) || !wire.ValidID(a.MAC) ||
		(a.Expires != 0 && a.Expires <= time.Now().Unix()) || a.Expires > 1<<53-1 {
		return false
	}
	info := "rmcsv/v2/chatgpt/organize/" + a.Connection + "/" + strconv.FormatInt(a.Expires, 10)
	key, err := hkdf.Key(sha256.New, o.Key, []byte(o.Vault), info, 32)
	if err != nil {
		return false
	}
	defer clear(key)
	mac := wire.MCPActionMAC(key, o.Vault, id, p.Base, p.Action, p.Document, p.Parent, p.Name, p.Favorite)
	return hmac.Equal([]byte(mac), []byte(a.MAC))
}

// Resolve from the root one level at a time. A duplicate folder name or a
// missing ancestor must never silently redirect a private document.
func uploadParent(docs []Document, folder string) (string, error) {
	parent := ""
	if folder == "" {
		return parent, nil
	}
	if !wire.ValidMCPFolder(folder) {
		return "", ErrInvalidProposal
	}
	for name := range strings.SplitSeq(folder, "/") {
		found := ""
		for _, d := range docs {
			if !d.Trash && d.Parent == parent && d.Kind == "folder" && d.Title == name {
				if found != "" {
					return "", ErrInvalidProposal
				}
				found = d.ID
			}
		}
		if found == "" {
			return "", ErrInvalidProposal
		}
		parent = found
	}
	return parent, nil
}
