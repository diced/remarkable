package vault

import (
	"encoding/json"
	"errors"
)

// PackRecovery returns an independent high-entropy offline secret and its encrypted
// owner state. Keep the secret separate from the archive. Refresh after rotation.
func PackRecovery(o *Owner) (secret, encrypted []byte, err error) {
	if err = o.Validate(); err != nil {
		return nil, nil, err
	}
	raw, err := json.Marshal(o)
	if err != nil {
		return nil, nil, err
	}
	defer clear(raw)
	secret = randomBytes(32)
	encrypted, err = seal(secret, "owner-recovery", raw)
	if err != nil {
		clear(secret)
		return nil, nil, err
	}
	return secret, encrypted, nil
}

func UnpackRecovery(secret, encrypted []byte) (*Owner, error) {
	raw, err := open(secret, "owner-recovery", encrypted)
	if err != nil {
		return nil, errors.New("recovery secret or encrypted bundle is invalid")
	}
	defer clear(raw)
	var o Owner
	if err = json.Unmarshal(raw, &o); err != nil {
		return nil, errors.New("invalid recovery data")
	}
	if err = o.Validate(); err != nil {
		return nil, err
	}
	return &o, nil
}
