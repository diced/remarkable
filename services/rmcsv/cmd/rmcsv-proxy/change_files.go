package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var documentUUID = regexp.MustCompile("(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
var changeID = regexp.MustCompile("^[0-9a-f]{64}$")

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
	seen := map[string]bool{}
	var total uint64
	for _, f := range z.File {
		name := strings.TrimSuffix(f.Name, "/")
		mode := f.Mode()
		if !fs.ValidPath(name) || name == "." || len(name) > 1024 || strings.ContainsAny(name, "\\:") || strings.IndexFunc(name, unicode.IsControl) >= 0 || seen[name] || f.Flags&1 != 0 || (!mode.IsRegular() && !mode.IsDir()) {
			return nil, errors.New("unsafe or duplicate archive member")
		}
		if f.UncompressedSize64 > 256<<20-total {
			return nil, errors.New("expanded archive exceeds 256 MiB")
		}
		total += f.UncompressedSize64
		seen[name] = true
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

func stageArchive(dir, id string, m documentFields, payload []byte) (documentFields, error) {
	files, err := checkedArchive(payload)
	if err != nil {
		return nil, err
	}
	var old string
	for _, f := range files {
		if strings.Contains(f.Name, "/") || !strings.HasSuffix(f.Name, ".content") {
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
	for _, f := range files {
		name := strings.TrimSuffix(f.Name, "/")
		tail, found := strings.CutPrefix(name, old)
		if !found || !(tail == "" || strings.HasPrefix(tail, "/") || strings.HasPrefix(tail, ".")) {
			return nil, errors.New("archive contains a different document")
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(filepath.Join(dir, filepath.FromSlash(id+tail)), 0700); err != nil {
				return nil, err
			}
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
			fields, e := readFields(b)
			if e != nil {
				return nil, e
			}
			if tail == ".metadata" {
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

// Only top-level native members are published. Moving the metadata last makes a
// new notebook discoverable only after its full data directory and source exist.
func stagedNames(dir, id string) ([]string, error) {
	names, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range names {
		if e.Name() != id+".metadata" {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return append(out, id+".metadata"), nil
}
