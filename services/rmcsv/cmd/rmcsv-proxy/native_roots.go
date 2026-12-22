package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"rmcsv/internal/endpoint"
	"rmcsv/internal/library"
	"rmcsv/internal/nativesync"
	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

type nativeOffer struct{ ID, Document, Metadata string }
type nativeState struct {
	Head  nativesync.Head
	Pin   string
	Epoch uint64
}
type nativeTransaction struct {
	Before, Hash string
	Generation   int64
	Settled      []nativeOffer
}

func (b *nativeBackend) Head(ctx context.Context) (nativesync.Head, error) {
	return b.processRoot(ctx, "", 0)
}
func (b *nativeBackend) Commit(ctx context.Context, id string, generation int64) (nativesync.Head, error) {
	if !wire.ValidID(id) || generation < 0 {
		return nativesync.Head{}, nativesync.ErrInvalid
	}
	return b.processRoot(ctx, id, generation)
}

func (b *nativeBackend) processRoot(ctx context.Context, id string, generation int64) (nativesync.Head, error) {
	b.roots.Lock()
	defer b.roots.Unlock()
	var st nativeState
	if err := ctx.Err(); err != nil {
		return st.Head, err
	}
	if b.rootBackoff != nil && time.Now().Before(b.rootRetryAt) {
		return st.Head, b.rootBackoff
	}
	b.rootBackoff = nil
	_, unlock, err := endpoint.StateLock(filepath.Dir(b.state), "proxy")
	if err != nil {
		return st.Head, err
	}
	defer unlock()
	var o vault.Owner
	if err = vault.Load(b.state, &o); err != nil {
		return st.Head, err
	}
	head, err := b.processRootLocked(ctx, &o, id, generation)
	if err != nil && ctx.Err() == nil && library.RelayUnavailable(err) {
		// Resuming a pending publication rechecks every file. Coalesce the
		// watcher and simultaneous native retries even on a bare gateway error.
		if retry := library.RelayRetryAt(err); !retry.IsZero() {
			b.rootBackoff, b.rootRetryAt = err, retry
		} else if _, statErr := os.Lstat(b.state + ".pending"); statErr == nil {
			b.rootBackoff, b.rootRetryAt = err, time.Now().Add(time.Second)
		}
	}
	return head, err
}

// The caller holds the tablet identity's writer lock, including during setup.
func (b *nativeBackend) processRootLocked(ctx context.Context, o *vault.Owner, id string, generation int64) (nativesync.Head, error) {
	var st nativeState
	var err error
	if err = b.currentNative(ctx, o, &st); err != nil {
		return st.Head, err
	}
	if st.Epoch != o.Epoch {
		if err = b.commitNative(ctx, o, &st, st.Head.Hash, nil); err != nil {
			return st.Head, err
		}
	}
	if id == "" {
		err = b.refreshNative(ctx, o, &st)
		return st.Head, err
	}
	if generation != st.Head.Generation {
		if id == st.Head.Hash && generation+1 == st.Head.Generation {
			return st.Head, nil
		}
		return st.Head, nativesync.ErrConflict
	}
	if id == st.Head.Hash {
		return st.Head, nil
	}
	err = b.commitNative(ctx, o, &st, id, nil)
	return st.Head, err
}

func (b *nativeBackend) currentNative(ctx context.Context, o *vault.Owner, st *nativeState) error {
	var err error
	if err = library.ResumePublication(ctx, o, b.state); err != nil {
		return err
	}
	if o.Checkpoint == nil {
		return nativesync.ErrNotReady
	}
	if err = library.CheckPublishCheckpoint(ctx, o); err != nil {
		return err
	}
	name := filepath.Join(b.dir, "root.json")
	if err = vault.Load(name, st); errors.Is(err, os.ErrNotExist) {
		files, err := library.NativeFiles(ctx, o)
		if err != nil {
			return err
		}
		hash, err := b.encodeGraph(ctx, files)
		if err != nil {
			return err
		}
		generation, err := nativeSeedGeneration(b.source, hash)
		if err != nil {
			return err
		}
		*st = nativeState{Head: nativesync.Head{Hash: hash, Generation: generation}, Pin: o.Checkpoint.ID(), Epoch: o.Epoch}
		if err = b.rememberHead(st.Head); err != nil {
			return err
		}
		if err = vault.Create(name, st); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if !wire.ValidID(st.Head.Hash) || st.Head.Generation < 1 {
		return nativesync.ErrNotReady
	}
	journal := filepath.Join(b.dir, "commit.json")
	var tx nativeTransaction
	if err = vault.Load(journal, &tx); err == nil {
		if err = b.finishNative(ctx, o, st, &tx); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if st.Pin != o.Checkpoint.ID() {
		return errors.New("native routing checkpoint differs from the vault; verify the tablet backup before reseeding")
	}
	// The server volume and the tablet identity can be restored together. An
	// independently newer checkpoint written by xochitl still takes precedence.
	cached, exists, err := tabletCachedHead(b.source)
	if err != nil {
		return err
	}
	if exists && (cached.Generation > st.Head.Generation || (cached.Generation == st.Head.Generation && cached.Hash != st.Head.Hash)) {
		return errors.New("tablet sync checkpoint is newer than or diverges from the native service")
	}
	return nil
}

// Record each native generation locally. The tablet's .tree remains xochitl's:
// a different root at the same generation identifies a different cloud history.
func (b *nativeBackend) rememberHead(h nativesync.Head) error {
	dir := filepath.Join(b.dir, "generations")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	path := filepath.Join(dir, strconv.FormatInt(h.Generation, 10))
	var hash string
	err := vault.Load(path, &hash)
	if errors.Is(err, os.ErrNotExist) {
		return vault.Create(path, h.Hash)
	}
	if err == nil && hash != h.Hash {
		return nativesync.ErrConflict
	}
	return err
}

func (b *nativeBackend) Enable(ctx context.Context, fromPreviousRoute bool) error {
	b.roots.Lock()
	defer b.roots.Unlock()
	_, unlock, err := endpoint.StateLock(filepath.Dir(b.state), "proxy")
	if err != nil {
		return err
	}
	defer unlock()
	var owner vault.Owner
	if err = vault.Load(b.state, &owner); err != nil {
		return err
	}
	marker := filepath.Join(filepath.Dir(b.state), "native-enabled")
	var pin string
	markerErr := vault.Load(marker, &pin)
	if markerErr == nil && pin != owner.Vault {
		return errors.New("native routing marker belongs to another vault")
	}
	if markerErr != nil && !errors.Is(markerErr, os.ErrNotExist) {
		return markerErr
	}
	var st nativeState
	if err = b.currentNative(ctx, &owner, &st); err != nil {
		return err
	}
	if err = b.rememberHead(st.Head); err != nil {
		return err
	}
	if fromPreviousRoute {
		cached, exists, e := tabletCachedHead(b.source)
		if e != nil {
			return e
		}
		if exists {
			var known string
			e = vault.Load(filepath.Join(b.dir, "generations", strconv.FormatInt(cached.Generation, 10)), &known)
			if e != nil && !errors.Is(e, os.ErrNotExist) {
				return e
			}
			if known != cached.Hash {
				return errors.New("the previous cloud has a different native root; preserve both libraries before switching routes")
			}
		} else if st.Head.Generation != 1 {
			return errors.New("the tablet has no cached sync generation for this existing native route")
		}
	}
	if errors.Is(markerErr, os.ErrNotExist) {
		return vault.Create(marker, owner.Vault)
	}
	return nil
}

func sharedNativePath(name string) bool { _, ok := nativePath(name); return ok }

func (b *nativeBackend) commitNative(ctx context.Context, o *vault.Owner, st *nativeState, id string, receipts []nativeOffer) error {
	if st.Head.Generation == 1<<63-1 {
		return nativesync.ErrLimit
	}
	graph, err := b.decodeGraph(ctx, id)
	if err != nil {
		return err
	}
	tx := nativeTransaction{Before: st.Pin, Hash: id, Generation: st.Head.Generation + 1, Settled: receipts}
	j := filepath.Join(b.dir, "commit.json")
	journaled := false
	if err = library.PublishNative(ctx, o, b.state, graph, sharedNativePath, func() error {
		e := vault.Create(j, &tx)
		journaled = e == nil
		return e
	}); err != nil {
		if journaled {
			if _, e := os.Lstat(b.state + ".pending"); errors.Is(e, os.ErrNotExist) && o.Checkpoint.ID() == tx.Before {
				if e = os.Remove(j); e != nil {
					return errors.Join(err, e)
				}
			}
		}
		return err
	}
	return b.saveNative(ctx, o, st, &tx)
}

func (b *nativeBackend) finishNative(ctx context.Context, o *vault.Owner, st *nativeState, tx *nativeTransaction) error {
	if !wire.ValidID(tx.Hash) || tx.Generation < 1 {
		return nativesync.ErrInvalid
	}
	if st.Head.Generation == tx.Generation && st.Pin == o.Checkpoint.ID() && st.Head.Hash == tx.Hash {
		return b.saveNative(ctx, o, st, tx)
	}
	if tx.Before != st.Pin || tx.Generation != st.Head.Generation+1 {
		return nativesync.ErrConflict
	}
	if o.Checkpoint.ID() == tx.Before {
		graph, err := b.decodeGraph(ctx, tx.Hash)
		if err != nil {
			return err
		}
		if err = library.PublishNative(ctx, o, b.state, graph, sharedNativePath, nil); err != nil {
			return err
		}
	} else if o.Checkpoint.Parent != tx.Before {
		return nativesync.ErrConflict
	} else {
		// An intervening manual publication must never acknowledge an unrelated
		// native root simply because both extend the same checkpoint.
		files, err := library.NativeFiles(ctx, o)
		if err != nil {
			return err
		}
		graph, err := b.decodeGraph(ctx, tx.Hash)
		if err != nil {
			return err
		}
		for name, ref := range files {
			if _, ok := nativePath(name); !ok {
				continue
			}
			if graph[name].Hash != ref.Hash {
				return nativesync.ErrConflict
			}
			delete(graph, name)
		}
		if len(graph) != 0 {
			return nativesync.ErrConflict
		}
	}
	return b.saveNative(ctx, o, st, tx)
}

func (b *nativeBackend) saveNative(ctx context.Context, o *vault.Owner, st *nativeState, tx *nativeTransaction) error {
	next := nativeState{Head: nativesync.Head{Hash: tx.Hash, Generation: tx.Generation}, Pin: o.Checkpoint.ID(), Epoch: o.Epoch}
	if err := b.rememberHead(next.Head); err != nil {
		return err
	}
	if err := vault.Save(filepath.Join(b.dir, "root.json"), &next); err != nil {
		return err
	}
	*st = next
	for _, r := range tx.Settled {
		if err := os.MkdirAll(filepath.Join(b.dir, "receipts"), 0700); err != nil {
			return err
		}
		if err := vault.Save(filepath.Join(b.dir, "receipts", r.ID), &r); err != nil {
			return err
		}
		if err := library.RetireProposal(ctx, o, r.ID); err != nil {
			return err
		}
	}
	if err := os.Remove(filepath.Join(b.dir, "commit.json")); err != nil {
		return err
	}
	b.requestMCPRefresh()
	return nil
}
