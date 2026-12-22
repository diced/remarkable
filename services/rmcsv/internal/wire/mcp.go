package wire

import (
	"bytes"
	"crypto/ecdh"
	"crypto/hpke"
	"encoding/binary"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The 12-byte tag plus the X25519 encapsulation and GCM tag has the same
// overhead as the normal proposal salt, nonce and tag.
const MCPPrefix = "rmcsv-mcp-v1"

func MCPContext(vaultID, proposalID string, preview bool) []byte {
	label := "rmcsv/v2/mcp-upload"
	if preview {
		label += "-preview"
	}
	return []byte(label + "\x00" + vaultID + "\x00" + proposalID)
}

// SealMCPUpload only requires the recipient's public key. The private key
// stays with the approving reader and the tablet.
func SealMCPUpload(recipient, vaultID, proposalID string, preview bool, header, payload []byte) ([]byte, error) {
	raw, err := DecodeID(recipient)
	if err != nil || !ValidID(vaultID) || !ValidID(proposalID) || len(header) == 0 ||
		len(header) > MaxProposalHeader || len(payload) > MaxProposalFile || (preview && len(payload) > 0) {
		return nil, errors.New("invalid MCP upload")
	}
	pub, err := hpke.DHKEM(ecdh.X25519()).NewPublicKey(raw)
	if err != nil {
		return nil, err
	}
	plain := make([]byte, 4+len(header)+len(payload))
	defer clear(plain)
	binary.BigEndian.PutUint32(plain, uint32(len(header)))
	copy(plain[4:], header)
	copy(plain[4+len(header):], payload)
	box, err := hpke.Seal(pub, hpke.HKDFSHA256(), hpke.AES256GCM(), MCPContext(vaultID, proposalID, preview), plain)
	if err != nil {
		return nil, err
	}
	return append([]byte(MCPPrefix), box...), nil
}

func ValidChangeTitle(s string) bool {
	return strings.TrimSpace(s) != "" && utf8.ValidString(s) && len(s) <= 512 && !strings.ContainsAny(s, "/\\") && strings.IndexFunc(s, unicode.IsControl) < 0
}

// A hosted upload may target the root or an exact, relative folder path.
func ValidMCPFolder(folder string) bool {
	if folder == "" {
		return true
	}
	if len(folder) > 2048 || strings.Count(folder, "/") >= 128 {
		return false
	}
	for part := range strings.SplitSeq(folder, "/") {
		if !ValidChangeTitle(part) || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func HasPDFMarkers(data []byte) bool {
	return bytes.Contains(data[:min(1024, len(data))], []byte("%PDF-")) &&
		bytes.Contains(data[max(0, len(data)-65536):], []byte("%%EOF"))
}
