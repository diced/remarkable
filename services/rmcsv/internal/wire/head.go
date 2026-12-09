// Package wire defines public revision records shared by the relay and endpoints.
package wire

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
)

// Head is the only public description of a snapshot. Manifest addresses ciphertext.
type Head struct {
	Vault     string `json:"vault"`
	Sequence  uint64 `json:"sequence"`
	Parent    string `json:"parent"`
	Manifest  string `json:"manifest"`
	Signature []byte `json:"signature"`
}

var lowercaseHex = func() [256]bool {
	var allowed [256]bool
	for _, digit := range "0123456789abcdef" {
		allowed[digit] = true
	}
	return allowed
}()

// ValidID checks the canonical representation used for 32-byte protocol identifiers.
func ValidID(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	for i := range len(s) {
		if !lowercaseHex[s[i]] {
			return false
		}
	}
	return true
}

func DecodeID(s string) ([]byte, error) {
	if len(s) != 64 {
		return nil, errors.New("expected a 32-byte lowercase hex identifier")
	}
	if !ValidID(s) {
		return nil, errors.New("invalid lowercase hex identifier")
	}
	return hex.DecodeString(s)
}

// A genesis head has no parent. All other signed fields have fixed-width encodings.
func (h Head) SigningBytes() ([]byte, error) {
	pub, err := DecodeID(h.Vault)
	if err != nil {
		return nil, err
	}
	manifest, err := DecodeID(h.Manifest)
	if err != nil {
		return nil, err
	}
	if h.Sequence == 0 || ((h.Sequence == 1) != (h.Parent == "")) {
		return nil, errors.New("invalid revision or parent")
	}
	message := append([]byte("rmcsv/v2/head\x00"), pub...)
	message = binary.BigEndian.AppendUint64(message, h.Sequence)
	if h.Parent != "" {
		parent, err := DecodeID(h.Parent)
		if err != nil {
			return nil, err
		}
		message = append(message, parent...)
	}
	return append(message, manifest...), nil
}

func (h Head) Verify() error {
	msg, err := h.SigningBytes()
	if err != nil {
		return err
	}
	public, _ := hex.DecodeString(h.Vault)
	if !ed25519.Verify(public, msg, h.Signature) {
		return errors.New("invalid tablet signature on revision")
	}
	return nil
}

// ID covers the complete signed revision, independent of its JSON representation.
func (h Head) ID() string {
	msg, err := h.SigningBytes()
	if err != nil || len(h.Signature) != ed25519.SignatureSize {
		return ""
	}
	id := sha256.Sum256(append(msg, h.Signature...))
	return hex.EncodeToString(id[:])
}
