package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
)

// Encrypted size includes a salt, a GCM nonce and tag, and a padded length field.
const MaxPlaintext = 16 << 20
const page = 4096
const saltSize = 32
const gcmOverhead = 12 + 16
const MaxCiphertext = saltSize + gcmOverhead + MaxPlaintext + page

var errObject = errors.New("invalid encrypted object or key")

func randomBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func objectCipher(key, salt []byte, kind string) (cipher.AEAD, error) {
	if len(key) != 32 || len(salt) != saltSize {
		return nil, errObject
	}
	dek, err := hkdf.Key(sha256.New, key, salt, "rmcsv/v2/"+kind, 32)
	if err != nil {
		return nil, err
	}
	defer clear(dek)
	block, err := aes.NewCipher(dek)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func Seal(key []byte, kind string, plaintext []byte) ([]byte, error) {
	if kind != "chunk" && kind != "manifest" && kind != "screen-signal" && kind != "screen-answer" {
		return nil, errors.New("unknown object type")
	}
	return seal(key, kind, plaintext)
}

// CiphertextSize returns the encoded size for a valid plaintext length in [0, MaxPlaintext].
func CiphertextSize(plaintextSize int) int {
	return saltSize + gcmOverhead + ((plaintextSize+4+page-1)/page)*page
}

func seal(key []byte, kind string, plaintext []byte) ([]byte, error) {
	if len(plaintext) > MaxPlaintext {
		return nil, errors.New("object exceeds plaintext limit")
	}
	salt := randomBytes(saltSize)
	a, err := objectCipher(key, salt, kind)
	if err != nil {
		return nil, err
	}
	// The length and padding share the output buffer. Seal overwrites them
	// in place, so a tablet needn't hold a second copy of each file chunk.
	out := make([]byte, saltSize, CiphertextSize(len(plaintext)))
	copy(out, salt)
	padded := out[saltSize : cap(out)-a.Overhead()]
	binary.BigEndian.PutUint32(padded, uint32(len(plaintext)))
	copy(padded[4:], plaintext)
	sealed := a.Seal(padded[:0], nil, padded, nil)
	return append(out, sealed...), nil
}

func Open(key []byte, kind string, ciphertext []byte) ([]byte, error) {
	if kind != "chunk" && kind != "manifest" && kind != "screen-signal" && kind != "screen-answer" {
		return nil, errors.New("unknown object type")
	}
	return open(key, kind, ciphertext)
}

func open(key []byte, kind string, ciphertext []byte) ([]byte, error) {
	return openInto(nil, key, kind, ciphertext)
}

func openInto(dst, key []byte, kind string, ciphertext []byte) ([]byte, error) {
	body := len(ciphertext) - saltSize - gcmOverhead
	if body < page || body%page != 0 || len(ciphertext) > MaxCiphertext {
		return nil, errObject
	}
	a, err := objectCipher(key, ciphertext[:saltSize], kind)
	if err != nil {
		return nil, err
	}
	padded, err := a.Open(dst, nil, ciphertext[saltSize:], nil)
	if err != nil {
		return nil, errObject
	}
	n := binary.BigEndian.Uint32(padded)
	if uint64(n) > MaxPlaintext || uint64(n) > uint64(len(padded)-4) || len(padded)-int(n)-4 >= page {
		clear(padded)
		return nil, errObject
	}
	return padded[4 : 4+n : 4+n], nil
}

// OpenManifest returns the encryption period whose key authenticated the object.
// The period is itself encrypted. Trying older keys shares one output buffer.
func (a *Access) OpenManifest(ciphertext []byte) ([]byte, uint64, error) {
	if a == nil {
		return nil, 0, errors.New("reader requires enrollment")
	}
	if len(ciphertext) > MaxCiphertext {
		return nil, 0, errObject
	}
	dst := make([]byte, 0, len(ciphertext))
	if plain, err := openInto(dst, a.Key, "manifest", ciphertext); err == nil {
		return plain, a.Epoch, nil
	}
	for epoch, key := range a.PreviousKeys {
		if plain, err := openInto(dst, key, "manifest", ciphertext); err == nil {
			return plain, epoch, nil
		}
	}
	return nil, 0, errObject
}
