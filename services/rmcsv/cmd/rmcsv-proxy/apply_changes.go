package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"rmcsv/internal/endpoint"
	"rmcsv/internal/library"
	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

// The signed native graph includes changes already staged from this proposal queue.
type changeSource struct {
	files map[string]library.NativeObject
	owner *vault.Owner
}

var errDescriptorRead = errors.New("could not read verified native metadata")

func digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// A pre-native release may have stopped mid-import. Preserve its journal.
func pendingProposal(work string) (string, error) {
	var pending struct{ Request string }
	raw, err := endpoint.ReadFile(filepath.Join(work, "change-inbox", "pending", "plan.json"), 4<<20, true)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if json.Unmarshal(raw, &pending) != nil || !wire.ValidID(pending.Request) {
		return "", errors.New("invalid legacy import journal")
	}
	return pending.Request, nil
}

func (v changeSource) checkedFields(ctx context.Context, id string, expected map[string]string) (documentFields, error) {
	if !documentUUID.MatchString(id) {
		return nil, errors.New("invalid native document ID")
	}
	key := id + ".metadata"
	ref, ok := v.files[key]
	if !ok || ref.Hash != expected[key] {
		return nil, errors.New("tablet metadata changed; refresh the backup and submit the change again")
	}
	if ref.Size > 4<<20 {
		return nil, fmt.Errorf("%w: descriptor exceeds size limit", errDescriptorRead)
	}
	var buf bytes.Buffer
	err := library.FetchNativeObject(ctx, v.owner, ref, &buf)
	defer clear(buf.Bytes())
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errDescriptorRead, err)
	}
	return readFields(buf.Bytes())
}

func (v changeSource) checkAncestors(ctx context.Context, parent, moving string, base map[string]string) error {
	seen := map[string]bool{}
	for parent != "" {
		if seen[parent] || parent == moving || len(seen) >= 128 {
			return errors.New("destination is inside the selected folder or has an invalid hierarchy")
		}
		m, err := v.checkedFields(ctx, parent, base)
		if err != nil {
			return err
		}
		if m.text("type") != "CollectionType" || m.trashed() {
			return errors.New("destination folder is unavailable")
		}
		seen[parent] = true
		parent = m.text("parent")
	}
	return nil
}

func (v changeSource) checkTrashFolder(base map[string]string) error {
	found := 0
	for name, ref := range v.files {
		id, ok := strings.CutSuffix(name, ".metadata")
		if !ok || !documentUUID.MatchString(id) {
			continue
		}
		found++
		// These references come from the signed snapshot or a previously
		// validated change. Comparing their hashes requires no per-file GET.
		if ref.Hash != base[name] {
			return errors.New("folder membership changed; sync and review the folder again")
		}
	}
	expected := 0
	for name := range base {
		if id, ok := strings.CutSuffix(name, ".metadata"); ok && documentUUID.MatchString(id) {
			expected++
		}
	}
	if found != expected {
		return errors.New("folder membership changed; sync and review the folder again")
	}
	return nil
}

func (v changeSource) stageChange(ctx context.Context, dir, document string, p tabletProposal, data []byte, base map[string]string) error {
	if p.Action == "folder" || p.Action == "upload" {
		if err := v.checkAncestors(ctx, p.Parent, "", base); err != nil {
			return err
		}
		return stageNewDocument(dir, document, p, data)
	}
	m, err := v.checkedFields(ctx, p.Document, base)
	if err != nil {
		return err
	}
	kind := m.text("type")
	if kind != "CollectionType" && kind != "DocumentType" {
		return errors.New("unrecognized native metadata")
	}
	if p.Action != "restore" {
		if m.trashed() {
			return errors.New("restore this item first")
		}
		if err := v.checkAncestors(ctx, m.text("parent"), p.Document, base); err != nil {
			return err
		}
	}
	switch p.Action {
	case "rename":
		if !wire.ValidChangeTitle(p.Name) {
			return errors.New("invalid name")
		}
		m.set("visibleName", p.Name)
	case "favorite":
		if p.Favorite == nil {
			return errors.New("choose a favorite state")
		}
		m.set("pinned", *p.Favorite)
	case "move", "restore":
		if p.Action == "restore" && !m.trashed() {
			return errors.New("restore the enclosing folder first")
		}
		if err := v.checkAncestors(ctx, p.Parent, p.Document, base); err != nil {
			return err
		}
		if p.Action == "restore" && kind == "DocumentType" {
			if v.files[p.Document+".content"].Size <= 0 {
				return errors.New("this item has no native content to restore")
			}
		}
		m.set("parent", p.Parent)
		m.set("deleted", false)
	case "trash":
		if kind == "CollectionType" {
			if err := v.checkTrashFolder(base); err != nil {
				return err
			}
		}
		m.set("parent", "trash")
	default:
		return errors.New("unsupported library change")
	}
	var version int64
	if v := m["version"]; v != nil && (json.Unmarshal(v, &version) != nil || version < 0 || version >= 1<<63-1) {
		return errors.New("invalid native metadata version")
	}
	m.set("version", version+1)
	m.set("lastModified", strconv.FormatInt(time.Now().UnixMilli(), 10))
	m.set("metadatamodified", true)
	m.set("synced", false)
	return stageJSON(dir, p.Document+".metadata", m)
}
