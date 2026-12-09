package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"rmcsv/internal/endpoint"
)

type changePlan struct {
	Source, Document string
}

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
	if json.Unmarshal(raw, &pending) != nil || !changeID.MatchString(pending.Request) {
		return "", errors.New("invalid legacy import journal")
	}
	return pending.Request, nil
}

func checkedFields(source, id string, expected map[string]string) (documentFields, error) {
	if !documentUUID.MatchString(id) {
		return nil, errors.New("invalid native document ID")
	}
	key := id + ".metadata"
	b, err := endpoint.ReadFile(filepath.Join(source, key), 4<<20, false)
	if err != nil {
		return nil, err
	}
	if digest(b) != expected[key] {
		return nil, errors.New("tablet metadata changed; refresh the backup and submit the change again")
	}
	return readFields(b)
}

func checkAncestors(source, parent, moving string, base map[string]string) error {
	seen := map[string]bool{}
	for parent != "" {
		if seen[parent] || parent == moving || len(seen) >= 128 {
			return errors.New("destination is inside the selected folder or has an invalid hierarchy")
		}
		m, err := checkedFields(source, parent, base)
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

func checkTrashFolder(source string, base map[string]string) error {
	entries, err := os.ReadDir(source)
	if err != nil {
		return err
	}
	found := 0
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".metadata")
		if !ok || !documentUUID.MatchString(id) {
			continue
		}
		found++
		if _, err := checkedFields(source, id, base); err != nil {
			return err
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

func stageChange(dir string, plan *changePlan, p tabletProposal, data []byte, base map[string]string) error {
	source := plan.Source
	if p.Action == "folder" || p.Action == "upload" {
		if err := checkAncestors(source, p.Parent, "", base); err != nil {
			return err
		}
		return stageNewDocument(dir, plan.Document, p, data)
	}
	m, err := checkedFields(source, p.Document, base)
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
		if err := checkAncestors(source, m.text("parent"), p.Document, base); err != nil {
			return err
		}
	}
	switch p.Action {
	case "rename":
		if !validChangeTitle(p.Name) {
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
		if err := checkAncestors(source, p.Parent, p.Document, base); err != nil {
			return err
		}
		if p.Action == "restore" && kind == "DocumentType" {
			info, e := os.Lstat(filepath.Join(source, p.Document+".content"))
			if e != nil || !info.Mode().IsRegular() || info.Size() == 0 {
				return errors.New("this item has no native content to restore")
			}
		}
		m.set("parent", p.Parent)
		m.set("deleted", false)
	case "trash":
		if kind == "CollectionType" {
			if err := checkTrashFolder(source, base); err != nil {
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
