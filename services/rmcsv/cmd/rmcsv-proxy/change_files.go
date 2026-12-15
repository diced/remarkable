package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"rmcsv/internal/library"
	"rmcsv/internal/vault"
)

var documentUUID = regexp.MustCompile("(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")

type documentFields map[string]json.RawMessage

func (m documentFields) set(k string, v any)  { m[k], _ = json.Marshal(v) }
func (m documentFields) text(k string) string { var v string; _ = json.Unmarshal(m[k], &v); return v }
func (m documentFields) trashed() bool {
	return m.text("parent") == "trash" || string(m["deleted"]) == "true"
}

func readFields(b []byte) (documentFields, error) {
	var m documentFields
	if json.Unmarshal(b, &m) != nil || m == nil {
		return nil, errors.New("invalid native document descriptor")
	}
	return m, nil
}

func validChangeTitle(s string) bool {
	return strings.TrimSpace(s) != "" && utf8.ValidString(s) && len(s) <= 512 && !strings.ContainsAny(s, "/\\") && strings.IndexFunc(s, unicode.IsControl) < 0
}

func stageFile(dir, name string, r io.Reader, limit int64) error {
	dest := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(r, limit+1))
	if err == nil && n > limit {
		err = errors.New("archive member exceeds size limit")
	}
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

func stageJSON(dir, name string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if strings.HasSuffix(name, ".metadata") {
		if err := library.CheckNativeMetadata(b); err != nil {
			return err
		}
	}
	return stageFile(dir, name, bytes.NewReader(b), int64(len(b)))
}

func newDocumentID(id string) string {
	// Stable across retries and unique to this random 256-bit proposal ID.
	return fmt.Sprintf("%s-%s-4%s-8%s-%s", id[:8], id[8:12], id[13:16], id[17:20], id[20:32])
}

func newDocumentFields(title, parent, kind string) documentFields {
	m := documentFields{}
	m.set("visibleName", title)
	m.set("parent", parent)
	m.set("type", kind)
	m.set("version", 1)
	m.set("pinned", false)
	m.set("synced", false)
	m.set("modified", true)
	m.set("createdTime", strconv.FormatInt(time.Now().UnixMilli(), 10))
	m["lastModified"] = m["createdTime"]
	return m
}

func checkedArchive(payload []byte) ([]*zip.File, error) {
	z, err := zip.NewReader(bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		return nil, errors.New("invalid ZIP")
	}
	if len(z.File) > 20000 {
		return nil, errors.New("too many archive members")
	}
	directories := make(map[string]bool, len(z.File))
	var total uint64
	for _, f := range z.File {
		name := strings.TrimSuffix(f.Name, "/")
		mode := f.Mode()
		_, duplicate := directories[name]
		if !fs.ValidPath(name) || name == "." || len(name) > 1024 || strings.ContainsAny(name, "\\:") || strings.IndexFunc(name, unicode.IsControl) >= 0 || duplicate || f.Flags&1 != 0 || (!mode.IsRegular() && !mode.IsDir()) {
			return nil, errors.New("unsafe or duplicate archive member")
		}
		if f.UncompressedSize64 > 256<<20-total {
			return nil, errors.New("expanded archive exceeds 256 MiB")
		}
		total += f.UncompressedSize64
		directories[name] = mode.IsDir()
	}
	// A file used as a parent can otherwise turn a permanent archive error
	// into a filesystem error that the queue keeps retrying.
	for name := range directories {
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			if isDir, exists := directories[dir]; exists && !isDir {
				return nil, errors.New("archive member has a file as its parent")
			}
		}
	}
	return z.File, nil
}

func smallMember(f *zip.File, limit uint64) ([]byte, error) {
	if f.UncompressedSize64 > limit {
		return nil, errors.New("archive descriptor is too large")
	}
	r, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(io.LimitReader(r, int64(limit)+1))
}

// Check the tablet's limits before extracting files or uploading any chunks.
// The replacement UUID has the same length as the original. Metadata is
// rewritten, so allow for its largest possible size in the document index.
func checkNativeArchive(files []*zip.File, id string) error {
	leafSize := func(name string, size uint64) int {
		return 2*sha256.Size + len(":0::0:\n") + len(name) + len(strconv.FormatUint(size, 10))
	}
	indexBytes := len("3\n") + leafSize(id+".metadata", library.MaxMetadataSize)
	// Every implicit parent is a separate path in the encrypted manifest.
	// Reject archives whose paths alone cannot fit, before touching the disk.
	dirs := make(map[string]bool)
	pathBytes := 0
	chargePath := func(name string) {
		raw, _ := json.Marshal(name)
		pathBytes += len(raw)
	}
	for _, f := range files {
		for part := range strings.SplitSeq(f.Name, "/") {
			if len(part) > 255 {
				return errors.New("native archive filename exceeds 255 bytes")
			}
		}
		if f.FileInfo().IsDir() || f.Name == id+".metadata" {
			continue
		}
		if _, shared := nativePath(f.Name); shared {
			indexBytes += leafSize(f.Name, f.UncompressedSize64)
			if indexBytes > nativeIndexLimit {
				return errors.New("native archive index exceeds the tablet limit")
			}
			chargePath(f.Name)
			for dir := path.Dir(f.Name); dir != "." && !dirs[dir]; dir = path.Dir(dir) {
				dirs[dir] = true
				chargePath(dir)
			}
			if pathBytes > vault.MaxPlaintext {
				return errors.New("native archive paths exceed the snapshot limit")
			}
		}
	}
	return nil
}

func stageArchive(dir, id string, m documentFields, payload []byte) (documentFields, error) {
	files, err := checkedArchive(payload)
	if err != nil {
		return nil, err
	}
	var old string
	for _, f := range files {
		if f.FileInfo().IsDir() || strings.Contains(f.Name, "/") || !strings.HasSuffix(f.Name, ".content") {
			continue
		}
		stem := strings.TrimSuffix(f.Name, ".content")
		if old != "" || !documentUUID.MatchString(stem) {
			return nil, errors.New("expected one notebook in the archive")
		}
		old = stem
	}
	if old == "" {
		return nil, errors.New("archive has no notebook descriptor")
	}
	if err := checkNativeArchive(files, old); err != nil {
		return nil, err
	}
	for _, f := range files {
		name := strings.TrimSuffix(f.Name, "/")
		tail, found := strings.CutPrefix(name, old)
		if !found || !(tail == "" || strings.HasPrefix(tail, "/") || strings.HasPrefix(tail, ".")) {
			return nil, errors.New("archive contains a different document")
		}
		if strings.HasPrefix(tail, ".metadata/") || (tail == ".metadata" && f.FileInfo().IsDir()) ||
			(!strings.Contains(tail, "/") && strings.HasSuffix(tail, ".metadata") && tail != ".metadata") {
			return nil, errors.New("archive contains an unexpected metadata path")
		}
		if f.FileInfo().IsDir() {
			// Native sync transmits files. stageFile creates their parents.
			continue
		}
		if tail == "" {
			return nil, errors.New("unexpected native member")
		}
		if tail == ".metadata" || tail == ".content" {
			b, e := smallMember(f, 8<<20)
			if e != nil {
				return nil, e
			}
			if tail == ".metadata" {
				fields, e := readFields(b)
				if e != nil {
					return nil, e
				}
				if fields.text("type") != "DocumentType" {
					return nil, errors.New("archive contains invalid document metadata")
				}
				for k, v := range m {
					fields[k] = v
				}
				fields.set("deleted", false)
				m = fields
				continue
			}
			var content *struct {
				FileType string `json:"fileType"`
			}
			if json.Unmarshal(b, &content) != nil || content == nil {
				return nil, errors.New("invalid notebook descriptor")
			}
			original := old + "." + content.FileType
			hasOriginal := slices.ContainsFunc(files, func(member *zip.File) bool {
				return member.Name == original && !member.FileInfo().IsDir() && member.UncompressedSize64 > 0
			})
			if err := library.CheckNativeContent(content.FileType, hasOriginal); err != nil {
				return nil, err
			}
		}
		r, e := f.Open()
		if e != nil {
			return nil, e
		}
		e = stageFile(dir, id+tail, r, int64(f.UncompressedSize64))
		closeErr := r.Close()
		if e != nil || closeErr != nil {
			return nil, errors.Join(e, closeErr)
		}
	}
	return m, nil
}

func stageNewDocument(dir, id string, p tabletProposal, payload []byte) error {
	title := p.Name
	if !validChangeTitle(title) {
		return errors.New("invalid document name")
	}
	m := newDocumentFields(title, p.Parent, "DocumentType")
	var err error
	switch {
	case p.Action == "folder":
		m.set("type", "CollectionType")
		err = stageJSON(dir, id+".content", struct{}{})
	case p.Format == "rmdoc":
		m, err = stageArchive(dir, id, m, payload)
	case p.Format == "pdf" || p.Format == "epub":
		if p.Format == "pdf" {
			if !bytes.Contains(payload[:min(1024, len(payload))], []byte("%PDF-")) || !bytes.Contains(payload[max(0, len(payload)-65536):], []byte("%%EOF")) {
				return errors.New("incomplete PDF file")
			}
		} else {
			files, e := checkedArchive(payload)
			if e != nil {
				return e
			}
			var mime, container bool
			for _, f := range files {
				if f.Name == "mimetype" {
					b, e := smallMember(f, 20)
					if e != nil {
						return e
					}
					mime = string(b) == "application/epub+zip"
				}
				if f.Name == "META-INF/container.xml" && f.UncompressedSize64 > 0 {
					container = true
				}
			}
			if !mime || !container {
				return errors.New("invalid EPUB container")
			}
		}
		err = stageFile(dir, id+"."+p.Format, bytes.NewReader(payload), int64(len(payload)))
		if err == nil {
			err = stageJSON(dir, id+".content", map[string]any{"fileType": p.Format, "pages": []string{}, "pageCount": 0, "orientation": "portrait", "lineHeight": -1, "fontName": "", "margins": 180, "textScale": 1, "transform": map[string]int{"m11": 1, "m22": 1, "m33": 1, "m12": 0, "m13": 0, "m21": 0, "m23": 0, "m31": 0, "m32": 0}})
		}
	default:
		return errors.New("unsupported upload format")
	}
	if err != nil {
		return err
	}
	return stageJSON(dir, id+".metadata", m)
}
