package library

import (
	"context"
	"errors"
	"io"
	"os"

	"rmcsv/internal/vault"
)

// verifyFiles checks both the encrypted chunk addresses and the authenticated
// plaintext file hashes/lengths, without materializing plaintext on disk.
func verifyFiles(ctx context.Context, a *vault.Access, m *manifest) error {
	key := epochKey(a, m.Epoch)
	if len(key) != 32 {
		return errors.New("missing encryption key for this snapshot")
	}
	for _, e := range m.Entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !e.Dir {
			if err := streamFile(ctx, a, key, e, io.Discard); err != nil {
				return err
			}
		}
	}
	return nil
}

// ReconcileRecovered is an explicit operation for a fenced writer restored from
// an offline kit. The caller holds the exclusive state lock. Only the local
// checkpoint can change; this function makes read requests to the relay.
func ReconcileRecovered(ctx context.Context, owner *vault.Owner, stateFile string) error {
	if err := owner.Validate(); err != nil {
		return err
	}
	if owner.Checkpoint == nil {
		return errors.New("recovery kit has no signed checkpoint to anchor verification")
	}
	if _, err := os.Lstat(stateFile + ".pending"); err == nil {
		return errors.New("resolve the pending publication before reconciling a recovery kit")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tip, err := verifiedTip(ctx, &owner.Access)
	if err != nil {
		return err
	}
	m, err := loadManifest(ctx, &owner.Access, tip)
	if err != nil {
		return err
	}
	// A kit made between rotate and the next publication holds the new key,
	// while its exact signed checkpoint still uses the preceding epoch.
	pendingRotation := m.Epoch == owner.Epoch-1 && owner.RotatedAt == tip.Sequence && sameHead(tip, owner.Checkpoint)
	if m.Epoch != owner.Epoch && !pendingRotation {
		return errors.New("recovery kit does not hold the current snapshot epoch; use a kit from that epoch")
	}
	if err = verifyFiles(ctx, &owner.Access, m); err != nil {
		return err
	}
	// A moving head means the old writer may still be active. Preserve the
	// kit's existing pin so the operator can first ensure exclusive custody.
	confirmed, err := getHead(ctx, &owner.Access, 0)
	if err != nil {
		return err
	}
	if !sameHead(tip, confirmed) {
		return errors.New("relay head changed during verification; keep the previous writer fenced and retry")
	}
	next := *owner
	next.Checkpoint = tip
	if err = vault.Save(stateFile, &next); err != nil {
		return err
	}
	*owner = next
	return nil
}

// AcceptReaderGrant normally works offline. If another renewal arrived before
// the reader opened its previous grant, prove that outstanding checkpoint using
// signed history alone. The reader may already be missing the latest content key.
func AcceptReaderGrant(ctx context.Context, reader *vault.Reader, grant *vault.Grant, pin string) error {
	if err := reader.Accept(grant, pin); !errors.Is(err, vault.ErrPendingGrant) {
		return err
	}
	old := reader.Access
	child, err := walkBack(ctx, old, old.GrantFloor, old.Checkpoint.Sequence+1)
	if err != nil {
		return err
	}
	if child.Parent != old.Checkpoint.ID() {
		return errors.New("pending grant diverges from the reader checkpoint")
	}
	verified := *old
	verified.Checkpoint, verified.GrantFloor = old.GrantFloor, nil
	next := *reader
	next.Access = &verified
	if err := next.Accept(grant, pin); err != nil {
		return err
	}
	*reader = next
	return nil
}

// Historical authenticates an explicitly selected revision against an existing
// local pin. Selecting an older snapshot never changes the reader's pin.
func Historical(ctx context.Context, a *vault.Access, sequence uint64) (*vault.Head, error) {
	if err := a.Validate(); err != nil {
		return nil, err
	}
	if a.Checkpoint == nil || sequence == 0 {
		return nil, errors.New("historical restore requires an enrolled reader and a positive revision")
	}
	anchor := a.Checkpoint
	if sequence > anchor.Sequence {
		return verifiedHead(ctx, a, sequence)
	}
	return walkBack(ctx, a, anchor, sequence)
}

// The starting head is already authenticated. Verify every signed parent link
// down to sequence, which may be the starting head itself.
func walkBack(ctx context.Context, a *vault.Access, anchor *vault.Head, sequence uint64) (*vault.Head, error) {
	for anchor.Sequence > sequence {
		parent, err := getHead(ctx, a, anchor.Sequence-1)
		if err != nil {
			return nil, err
		}
		if parent.ID() != anchor.Parent {
			return nil, errors.New("broken signed history before the requested revision")
		}
		anchor = parent
	}
	return anchor, nil
}
