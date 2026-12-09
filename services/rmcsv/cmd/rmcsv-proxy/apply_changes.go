package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"rmcsv/internal/endpoint"
)

type changePlan struct {
	Request, Source, Document, Before string
	Members                           []string
	After                             map[string]string
	Guards                            map[string]string
}

func digest(b []byte) string        { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func changeRoot(work string) string { return filepath.Join(work, "change-inbox") }

func readPlan(work string) (changePlan, error) {
	var p changePlan
	b, err := endpoint.ReadFile(filepath.Join(changeRoot(work), "pending", "plan.json"), 4<<20, true)
	if err != nil {
		return p, err
	}
	if json.Unmarshal(b, &p) != nil || !changeID.MatchString(p.Request) || !documentUUID.MatchString(p.Document) || len(p.Members) == 0 {
		return p, errors.New("invalid pending change journal")
	}
	return p, nil
}
func pendingProposal(work string) (string, error) {
	p, err := readPlan(work)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return p.Request, err
}
func proposalApplied(work, id string) (bool, error) {
	if !changeID.MatchString(id) {
		return false, errors.New("invalid proposal identifier")
	}
	_, err := endpoint.ReadFile(filepath.Join(changeRoot(work), "applied", id), 128, true)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
func flushDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func nativeOffline(source string) error {
	if runtime.GOOS != "linux" {
		return nil
	}
	root, err := filepath.EvalSymlinks("/home/root/.local/share/remarkable/xochitl")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	a, err := os.Stat(root)
	if err != nil {
		return err
	}
	b, err := os.Stat(source)
	if err != nil {
		return err
	}
	if !os.SameFile(a, b) {
		if within(root, source) || within(source, root) {
			return errors.New("choose the complete My files directory")
		}
		return nil
	}
	status, err := exec.Command("systemctl", "show", "xochitl.service", "--property=ActiveState", "--value").Output()
	if err != nil || strings.TrimSpace(string(status)) != "inactive" {
		return errors.New("save your work and manually stop xochitl before approving changes to My files")
	}
	// An independently launched xochitl (for example an XOVI wrapper) also owns the library.
	processes, err := os.ReadDir("/proc")
	if err != nil {
		return err
	}
	for _, entry := range processes {
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		name, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "comm"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if strings.TrimSpace(string(name)) == "xochitl" {
			return errors.New("xochitl is still running")
		}
	}
	return nil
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

func checkAncestors(source, parent, moving string, base, guards map[string]string) error {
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
		guards[parent+".metadata"] = base[parent+".metadata"]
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
		if err := checkAncestors(source, p.Parent, "", base, plan.Guards); err != nil {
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
	plan.Before = base[p.Document+".metadata"]
	if p.Action != "restore" {
		if m.trashed() {
			return errors.New("restore this item first")
		}
		if err := checkAncestors(source, m.text("parent"), p.Document, base, plan.Guards); err != nil {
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
		if err := checkAncestors(source, p.Parent, p.Document, base, plan.Guards); err != nil {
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

// Hash the relative names and bytes to recognize an already installed member
// after power loss. Directory shapes and empty files are part of this digest.
func memberDigest(path string) (string, error) {
	h := sha256.New()
	err := filepath.WalkDir(path, func(name string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(path, name)
		if err != nil {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		if e.IsDir() {
			fmt.Fprintf(h, "d%d:%s", len(rel), rel)
			return nil
		}
		if !info.Mode().IsRegular() {
			return errors.New("unexpected native member type")
		}
		fmt.Fprintf(h, "f%d:%s:%d:", len(rel), rel, info.Size())
		f, err := os.Open(name)
		if err != nil {
			return err
		}
		n, err := io.Copy(h, f)
		err = errors.Join(err, f.Close())
		if n != info.Size() {
			return errors.New("native member changed during verification")
		}
		return err
	})
	return hex.EncodeToString(h.Sum(nil)), err
}

func prepareChange(root string, plan changePlan, p tabletProposal, data []byte, expected map[string]string) error {
	stage, err := os.MkdirTemp(root, "preparing-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	dir := filepath.Join(stage, "files")
	if err = os.Mkdir(dir, 0700); err != nil {
		return err
	}
	if err = stageChange(dir, &plan, p, data, expected); err != nil {
		return err
	}
	plan.Members, err = stagedNames(dir, plan.Document)
	if err != nil {
		return err
	}
	for _, name := range plan.Members {
		if name != plan.Document+".metadata" || plan.Before == "" {
			if err := endpoint.Missing(filepath.Join(plan.Source, name)); err != nil {
				return errors.New("an existing tablet file would be replaced")
			}
		}
		plan.After[name], err = memberDigest(filepath.Join(dir, name))
		if err != nil {
			return err
		}
	}
	if err = stageJSON(stage, "plan.json", plan); err != nil {
		return err
	}
	if err = filepath.WalkDir(stage, func(path string, e fs.DirEntry, err error) error {
		if err == nil && e.IsDir() {
			return flushDir(path)
		}
		return err
	}); err != nil {
		return err
	}
	// Atomically publish the complete journal on the same filesystem as My files.
	if err = endpoint.RenameNewDirectory(stage, filepath.Join(root, "pending")); err != nil {
		return err
	}
	return flushDir(root)
}

func applyTabletProposal(source, work, id string, p tabletProposal, data []byte, expected map[string]string) error {
	if !changeID.MatchString(id) {
		return errors.New("invalid proposal identifier")
	}
	source, err := filepath.Abs(source)
	if err != nil {
		return err
	}
	source, err = filepath.EvalSymlinks(source)
	if err != nil {
		return err
	}
	private, err := filepath.Abs(work)
	if err != nil {
		return err
	}
	private, err = filepath.EvalSymlinks(private)
	if err != nil {
		return err
	}
	if within(source, private) || within(private, source) {
		return errors.New("private state and My files must be separate directories")
	}
	if err = nativeOffline(source); err != nil {
		return err
	}
	root := changeRoot(private)
	if err = os.MkdirAll(filepath.Join(root, "applied"), 0700); err != nil {
		return err
	}
	applied, err := proposalApplied(private, id)
	if err != nil {
		return err
	}
	pending, err := pendingProposal(private)
	if err != nil {
		return err
	}
	if applied {
		if pending == id {
			return finishChangeJournal(root)
		}
		return nil
	}
	if pending != "" && pending != id {
		return fmt.Errorf("finish pending change %s first", pending)
	}
	if pending == "" {
		doc := p.Document
		if p.Action == "folder" || p.Action == "upload" {
			doc = newDocumentID(id)
		}
		if !documentUUID.MatchString(doc) {
			return errors.New("invalid document identifier")
		}
		plan := changePlan{Request: id, Source: source, Document: doc, After: map[string]string{}, Guards: map[string]string{}}
		if err = prepareChange(root, plan, p, data, expected); err != nil {
			return err
		}
	}
	plan, err := readPlan(private)
	if err != nil {
		return err
	}
	if plan.Source != source {
		return errors.New("resume the pending change against the original My files directory")
	}
	for key, hash := range plan.Guards {
		b, err := endpoint.ReadFile(filepath.Join(source, key), 4<<20, false)
		if err != nil || digest(b) != hash {
			return errors.New("the destination or parent folder changed on the tablet")
		}
	}
	for _, name := range plan.Members {
		from := filepath.Join(root, "pending", "files", name)
		to := filepath.Join(source, name)
		if _, err = os.Lstat(from); errors.Is(err, os.ErrNotExist) {
			actual, e := memberDigest(to)
			if e != nil || actual != plan.After[name] {
				return errors.New("an installed member changed; review the interrupted import")
			}
			continue
		} else if err != nil {
			return err
		}
		if actual, e := memberDigest(from); e != nil || actual != plan.After[name] {
			return errors.New("staged member no longer matches the approved change")
		}
		if err = nativeOffline(source); err != nil {
			return err
		}
		if name == plan.Document+".metadata" && plan.Before != "" {
			b, e := endpoint.ReadFile(to, 4<<20, false)
			if e != nil || digest(b) != plan.Before {
				return errors.New("tablet metadata changed before approval completed")
			}
			if p.Action == "trash" {
				fields, e := readFields(b)
				if e != nil {
					return e
				}
				if fields.text("type") == "CollectionType" {
					if e = checkTrashFolder(source, expected); e != nil {
						return e
					}
				}
			}
			err = os.Rename(from, to)
		} else {
			err = endpoint.RenameNewDirectory(from, to)
		}
		if err != nil {
			return fmt.Errorf("install approved change (private state must share the My files filesystem): %w", err)
		}
		if err = flushDir(source); err != nil {
			return err
		}
		if err = flushDir(filepath.Dir(from)); err != nil {
			return err
		}
	}
	if err = endpoint.CreateFile(filepath.Join(root, "applied", id), []byte(plan.Document)); err != nil {
		return err
	}
	return finishChangeJournal(root)
}

// A journal can be canceled before its first rename. Once a member has moved,
// resume the transaction rather than deleting files from the live library.
func discardUnstartedChange(work string) error {
	p, err := readPlan(work)
	if err != nil {
		return err
	}
	for _, name := range p.Members {
		_, err = os.Lstat(filepath.Join(changeRoot(work), "pending", "files", name))
		if errors.Is(err, os.ErrNotExist) {
			return errors.New("this change has installed native files; retry approve to finish it")
		}
		if err != nil {
			return err
		}
	}
	return finishChangeJournal(changeRoot(work))
}
func finishChangeJournal(root string) error {
	// Rename first: a crash while removing an acknowledged journal cannot strand
	// a partially deleted plan at the path used for recovery.
	from := filepath.Join(root, "pending")
	done := filepath.Join(root, "finished")
	if err := os.RemoveAll(done); err != nil {
		return err
	}
	if err := os.Rename(from, done); err != nil {
		return err
	}
	if err := flushDir(root); err != nil {
		return err
	}
	return os.RemoveAll(done)
}
