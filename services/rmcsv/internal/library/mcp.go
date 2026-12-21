package library

import (
	"bytes"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/hpke"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"strings"

	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

// The hosted connector only knows the public recipient for this vault epoch.
// HPKE authenticates the envelope, but anyone with that public key can seal
// one. Accept only a new PDF, never the general library mutation vocabulary.
func openMCPUpload(o *vault.Owner, id string, box []byte) ([]byte, error) {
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
	if err != nil || !validMCPUpload(plain) {
		clear(plain)
		return nil, ErrInvalidProposal
	}
	return plain, nil
}

func validMCPUpload(plain []byte) bool {
	if len(plain) < 4 {
		return false
	}
	n := int(binary.BigEndian.Uint32(plain))
	if n <= 0 || n > wire.MaxProposalHeader || n > len(plain)-4 {
		return false
	}
	var p struct {
		Version int    `json:"version"`
		Base    string `json:"base"`
		Action  string `json:"action"`
		Name    string `json:"name"`
		Parent  string `json:"parent"`
		Folder  string `json:"folder"`
		Format  string `json:"format"`
		Created int64  `json:"created"`
	}
	decoder := json.NewDecoder(bytes.NewReader(plain[4 : 4+n]))
	decoder.DisallowUnknownFields()
	pdf := plain[4+n:]
	return decoder.Decode(&p) == nil && decoder.InputOffset() == int64(n) &&
		p.Version == 1 && p.Base != "" && p.Action == "upload" && p.Format == "pdf" &&
		p.Parent == "" && wire.ValidChangeTitle(p.Name) && wire.ValidMCPFolder(p.Folder) &&
		len(pdf) <= wire.MaxProposalFile && wire.HasPDFMarkers(pdf)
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
