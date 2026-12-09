package wire

import (
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
)

// Grant is a tablet-signed HPKE envelope addressed to a single reader.
type Grant struct {
	Vault      string `json:"vault"`
	Recipient  string `json:"recipient"`
	Ciphertext []byte `json:"ciphertext"`
	Signature  []byte `json:"signature"`
}

func (g *Grant) Context() []byte {
	// Both identifiers are fixed-width validated hex.
	return []byte("rmcsv/v2/reader-grant\x00" + g.Vault + g.Recipient)
}

func (g *Grant) SigningBytes() []byte {
	digest := sha256.Sum256(g.Ciphertext)
	return append(g.Context(), digest[:]...)
}

func (g *Grant) Validate() error {
	if g == nil || len(g.Ciphertext) < 48 || len(g.Ciphertext) > 65536 {
		return errors.New("invalid enrollment envelope")
	}
	signer, err := DecodeID(g.Vault)
	if err != nil {
		return err
	}
	if _, err = DecodeID(g.Recipient); err != nil {
		return err
	}
	if !ed25519.Verify(signer, g.SigningBytes(), g.Signature) {
		return errors.New("invalid tablet signature on enrollment")
	}
	return nil
}
