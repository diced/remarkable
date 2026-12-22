package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"

	"rmcsv/internal/library"
	"rmcsv/internal/nativesync"
	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

func (b *nativeBackend) refreshNative(ctx context.Context, o *vault.Owner, st *nativeState) error {
	index, err := library.ProposalIndex(ctx, o)
	if err != nil {
		return err
	}
	known := map[string]nativeOffer{}
	var fresh []string
	for _, p := range index {
		var receipt nativeOffer
		err = vault.Load(filepath.Join(b.dir, "receipts", p.ID), &receipt)
		if err == nil {
			if receipt.ID != p.ID || !documentUUID.MatchString(receipt.Document) || !wire.ValidID(receipt.Metadata) {
				return nativesync.ErrInvalid
			}
			if err = library.RetireProposal(ctx, o, p.ID); err != nil {
				return err
			}
			continue
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if !p.Conflict {
			fresh = append(fresh, p.ID)
		}
	}
	if len(fresh) == 0 {
		return nil
	}
	draft, err := library.NativeDraft(ctx, o)
	if err != nil {
		return err
	}
	dir := filepath.Join(b.dir, "website-stage")
	// The writer lock guarantees the previous generation of this directory is abandoned.
	if err = os.RemoveAll(dir); err != nil {
		return err
	}
	err = os.Mkdir(dir, 0700)
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	bases := map[string]map[string]string{}
	var receipts []nativeOffer
	for _, id := range fresh {
		receipt, err := b.stageWebsite(ctx, o, dir, id, draft, known, bases)
		if errors.Is(err, library.ErrInvalidProposal) {
			if err = library.ConflictProposal(ctx, o, id); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		known[id] = receipt
		receipts = append(receipts, receipt)
	}
	if len(receipts) == 0 {
		return nil
	}
	hash, err := b.encodeGraph(ctx, draft.Files)
	if err != nil {
		return err
	}
	return b.commitNative(ctx, o, st, hash, receipts)
}

func (b *nativeBackend) stageWebsite(ctx context.Context, o *vault.Owner, dir, id string, draft *library.NativeChanges, offered map[string]nativeOffer, bases map[string]map[string]string) (nativeOffer, error) {
	var r nativeOffer
	files := draft.Files
	plain, err := library.ReadProposal(ctx, o, id)
	if err != nil {
		return r, err
	}
	defer clear(plain)
	p, data, err := decodeProposal(plain)
	if err != nil {
		return r, library.ErrInvalidProposal
	}
	base, ok := bases[p.Base]
	if !ok || p.Folder != "" {
		// Resolve a hosted upload's path against its own signed snapshot.
		// checkAncestors then verifies that the current graph still agrees.
		var parent string
		base, parent, err = library.ProposalBaseline(ctx, o, p.Base, p.Folder)
		if err != nil {
			return r, err
		}
		if p.Folder != "" {
			p.Parent = parent
		}
		bases[p.Base] = base
	}
	if len(p.DependsOn) > 0 {
		base = maps.Clone(base)
		for _, dep := range p.DependsOn {
			v, ok := offered[dep]
			if !ok {
				if err = vault.Load(filepath.Join(b.dir, "receipts", dep), &v); errors.Is(err, os.ErrNotExist) {
					return r, library.ErrInvalidProposal
				} else if err != nil {
					return r, err
				}
			}
			if v.ID != dep || !documentUUID.MatchString(v.Document) || !wire.ValidID(v.Metadata) {
				return r, nativesync.ErrInvalid
			}
			base[v.Document+".metadata"] = v.Metadata
		}
	}
	doc := p.Document
	newDocument := p.Action == "folder" || p.Action == "upload"
	if newDocument {
		doc = newDocumentID(id)
	}
	if !documentUUID.MatchString(doc) {
		return r, library.ErrInvalidProposal
	}
	target := doc + ".metadata"
	if (newDocument && files[target].Hash != "") || (!newDocument && (base[target] == "" || base[target] != files[target].Hash)) {
		return r, library.ErrInvalidProposal
	}
	stage := filepath.Join(dir, id)
	if err = os.Mkdir(stage, 0700); err != nil {
		return r, err
	}
	defer os.RemoveAll(stage)
	view := changeSource{files: files, owner: o}
	if err = view.stageChange(ctx, stage, doc, p, data, base); err != nil {
		var pathErr *os.PathError
		if errors.Is(err, errDescriptorRead) || (errors.As(err, &pathErr) && !errors.Is(err, os.ErrNotExist)) {
			return r, err
		}
		return r, fmt.Errorf("%w: private import validation failed", library.ErrInvalidProposal)
	}
	refs, err := b.stageRefs(ctx, o, stage, files)
	if err != nil {
		return r, err
	}
	for name := range refs {
		if _, exists := files[name]; exists && (newDocument || name != target) {
			return r, library.ErrInvalidProposal
		}
	}
	if err := draft.Merge(refs); err != nil {
		return r, err
	}
	return nativeOffer{ID: id, Document: doc, Metadata: refs[target].Hash}, nil
}
