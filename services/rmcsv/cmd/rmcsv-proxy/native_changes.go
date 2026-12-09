package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"rmcsv/internal/library"
	"rmcsv/internal/nativesync"
	"rmcsv/internal/vault"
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
			if receipt.ID != p.ID || !documentUUID.MatchString(receipt.Document) || !changeID.MatchString(receipt.Metadata) {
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
	files, err := library.NativeFiles(ctx, o)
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
	view := filepath.Join(dir, "descriptors")
	if err = os.Mkdir(view, 0700); err != nil {
		return err
	}
	for name, ref := range files {
		if !strings.Contains(name, "/") && strings.HasSuffix(name, ".metadata") {
			if ref.Size > 4<<20 {
				return nativesync.ErrLimit
			}
			if err = fetchInto(ctx, o, ref, filepath.Join(view, name)); err != nil {
				return err
			}
		}
	}
	bases := map[string]map[string]string{}
	var receipts []nativeOffer
	for _, id := range fresh {
		receipt, err := b.stageWebsite(ctx, o, dir, view, id, files, known, bases)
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
	hash, err := b.encodeGraph(ctx, files)
	if err != nil {
		return err
	}
	return b.commitNative(ctx, o, st, hash, receipts)
}

func fetchInto(ctx context.Context, o *vault.Owner, r library.NativeObject, name string) error {
	f, err := os.OpenFile(name, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	return errors.Join(library.FetchNativeObject(ctx, o, r, f), f.Close())
}

func (b *nativeBackend) stageWebsite(ctx context.Context, o *vault.Owner, dir, view, id string, files map[string]library.NativeObject, offered map[string]nativeOffer, bases map[string]map[string]string) (nativeOffer, error) {
	var r nativeOffer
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
	if !ok {
		base, err = library.ProposalBaseline(ctx, o, p.Base)
		if err != nil {
			return r, err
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
			if v.ID != dep || !documentUUID.MatchString(v.Document) || !changeID.MatchString(v.Metadata) {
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
	// Only existence and size of .content are needed by stageChange's restore guard.
	if p.Action == "restore" && files[doc+".content"].Size > 0 {
		path := filepath.Join(view, doc+".content")
		if err = os.WriteFile(path, []byte{1}, 0600); err != nil {
			return r, err
		}
	}
	stage := filepath.Join(dir, id)
	if err = os.Mkdir(stage, 0700); err != nil {
		return r, err
	}
	defer os.RemoveAll(stage)
	plan := changePlan{Source: view, Document: doc}
	if err = stageChange(stage, &plan, p, data, base); err != nil {
		var pathErr *os.PathError
		if errors.As(err, &pathErr) && !errors.Is(err, os.ErrNotExist) {
			return r, err
		}
		return r, fmt.Errorf("%w: private import validation failed", library.ErrInvalidProposal)
	}
	refs, err := b.stageRefs(ctx, o, stage)
	if err != nil {
		return r, err
	}
	for name := range refs {
		if _, exists := files[name]; exists && (newDocument || name != target) {
			return r, library.ErrInvalidProposal
		}
	}
	maps.Copy(files, refs)
	if err = os.Rename(filepath.Join(stage, target), filepath.Join(view, target)); err != nil {
		return r, err
	}
	return nativeOffer{ID: id, Document: doc, Metadata: refs[target].Hash}, nil
}
