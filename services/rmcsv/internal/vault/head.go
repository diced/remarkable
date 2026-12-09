package vault

import (
	"crypto/ed25519"
	"errors"

	"rmcsv/internal/wire"
)

type Head = wire.Head

func (o *Owner) Sign(sequence uint64, parent, manifest string) (Head, error) {
	if err := o.Validate(); err != nil {
		return Head{}, err
	}
	if o.Checkpoint == nil {
		if sequence != 1 || parent != "" {
			return Head{}, errors.New("first revision must be genesis")
		}
	} else if sequence <= o.Checkpoint.Sequence || sequence != o.Checkpoint.Sequence+1 || parent != o.Checkpoint.ID() {
		return Head{}, errors.New("new head does not extend the local checkpoint")
	}
	h := Head{Vault: o.Vault, Sequence: sequence, Parent: parent, Manifest: manifest}
	msg, err := h.SigningBytes()
	if err != nil {
		return Head{}, err
	}
	h.Signature = ed25519.Sign(ed25519.NewKeyFromSeed(o.SigningSeed), msg)
	return h, nil
}
