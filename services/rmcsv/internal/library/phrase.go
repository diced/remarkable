package library

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/scrypt"
	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

func ValidatePassphrase(phrase string) error {
	if len(phrase) > 512 || !utf8.ValidString(phrase) || utf8.RuneCountInString(phrase) < 16 {
		return errors.New("use at least 16 characters, up to 512 UTF-8 bytes")
	}
	hasText := false
	for _, r := range phrase {
		if unicode.IsControl(r) {
			return errors.New("passphrases cannot contain control characters")
		}
		if !unicode.IsSpace(r) {
			hasText = true
		}
	}
	if !hasText {
		return errors.New("choose a passphrase with more than spaces")
	}
	return nil
}

type phraseEnvelope struct {
	Seed  []byte       `json:"seed"`
	Grant *vault.Grant `json:"grant"`
}

// An interrupted acknowledgement can be retried with the same identity and grant.
func phraseReader(ctx context.Context, o *vault.Owner, token string, aead cipher.AEAD, binding []byte) (*vault.Reader, bool, error) {
	raw, status, err := request(ctx, &o.Access, token, "GET", "/passphrase", nil, 128<<10)
	if status == 401 {
		reader, err := vault.NewReader()
		return reader, false, err
	}
	if err != nil {
		return nil, false, err
	}
	var box wire.PassphraseBox
	if json.Unmarshal(raw, &box) != nil || box.Version != 1 || len(box.Sealed) < aead.Overhead() {
		return nil, false, errors.New("invalid stored website login")
	}
	body, err := aead.Open(nil, nil, box.Sealed, binding)
	if err != nil {
		return nil, false, errors.New("could not verify the existing website login")
	}
	defer clear(body)
	var data phraseEnvelope
	if json.Unmarshal(body, &data) != nil || len(data.Seed) != 32 || data.Grant == nil {
		return nil, false, errors.New("invalid website reader")
	}
	reader := &vault.Reader{PrivateKey: data.Seed}
	if err := reader.Accept(data.Grant, o.Vault); err != nil {
		return nil, false, err
	}
	if reader.URL != o.URL || reader.Epoch > o.Epoch || reader.Checkpoint.Sequence > o.Checkpoint.Sequence ||
		(reader.Epoch == o.Epoch && !bytes.Equal(reader.Key, o.Key)) {
		return nil, false, errors.New("existing website login conflicts with the tablet")
	}
	current := reader.Checkpoint.ID() == o.Checkpoint.ID() && reader.Epoch == o.Epoch
	if !current {
		// A same-phrase update must follow the signed branch previously handed to that reader.
		tip, err := verifiedTip(ctx, reader.Access)
		if err != nil {
			return nil, false, err
		}
		if tip.ID() != o.Checkpoint.ID() {
			return nil, false, errors.New("website login history diverges from the tablet")
		}
	}
	return reader, current, nil
}

var ErrChooseNewPassword = errors.New("choose a different password for the new encryption period")

// SavePassphraseLogin wraps a read-only reader identity and its tablet-signed
// grant. The independent 32-byte halves are the AES key and relay read credential.
// Each vault has an independently generated random Ed25519 public identity for salt.
func SavePassphraseLogin(ctx context.Context, o *vault.Owner, phrase string, confirmReuse func() (bool, error)) error {
	if err := ValidatePassphrase(phrase); err != nil {
		return err
	}
	if err := o.Validate(); err != nil {
		return err
	}
	if o.Checkpoint == nil || o.Checkpoint.Sequence <= o.RotatedAt {
		return errors.New("publish the current vault before setting its website login")
	}
	// A restored writer can have a valid signature and an obsolete encryption key.
	// Preserve the existing website login until the tablet matches the relay.
	tip, err := getHead(ctx, &o.Access, 0)
	if err != nil {
		return err
	}
	if !sameHead(tip, o.Checkpoint) {
		return errors.New("relay head differs from the tablet checkpoint; website login is on hold")
	}
	binding := []byte("rmcsv/phrase/v1\x00" + o.Vault)
	secret := []byte(phrase)
	keys, err := scrypt.Key(secret, binding, 1<<17, 8, 1, 64)
	clear(secret)
	if err != nil {
		return err
	}
	defer clear(keys)
	if err := ctx.Err(); err != nil {
		return err
	}
	block, err := aes.NewCipher(keys[:32])
	if err != nil {
		return err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return err
	}
	token := hex.EncodeToString(keys[32:])
	reader, current, err := phraseReader(ctx, o, token, aead, binding)
	if err != nil {
		return err
	}
	defer clear(reader.PrivateKey)
	if current {
		return nil
	}
	// Only a successfully decrypted, signed login from a prior epoch triggers
	// this choice. Rewrapping it would restore access for every password holder.
	if reader.Access != nil && reader.Epoch < o.Epoch {
		if confirmReuse == nil {
			return ErrChooseNewPassword
		}
		approved, err := confirmReuse()
		if err != nil {
			return err
		}
		if !approved {
			return ErrChooseNewPassword
		}
	}
	pub, err := reader.PublicKey()
	if err != nil {
		return err
	}
	grant, err := o.Grant(pub)
	if err != nil {
		return err
	}
	body, err := json.Marshal(phraseEnvelope{reader.PrivateKey, grant})
	if err != nil {
		return err
	}
	defer clear(body)
	box := wire.PassphraseBox{Version: 1, Sealed: aead.Seal(nil, nil, body, binding)}
	payload, err := json.Marshal(wire.PassphraseRecord{PassphraseBox: box, TokenHash: digest([]byte(token))})
	if err != nil {
		return err
	}
	if _, _, err := request(ctx, &o.Access, o.WriteToken, "PUT", "/passphrase", payload, 1024); err != nil {
		return fmt.Errorf("saving website login: %w", err)
	}
	saved, _, err := request(ctx, &o.Access, token, "GET", "/passphrase", nil, 128<<10)
	if err != nil {
		return fmt.Errorf("confirming website login: %w", err)
	}
	var readback wire.PassphraseBox
	if json.Unmarshal(saved, &readback) != nil || readback.Version != box.Version || !bytes.Equal(readback.Sealed, box.Sealed) {
		return errors.New("the relay did not return the saved website login")
	}
	return nil
}
