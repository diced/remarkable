package library

import (
	"archive/zip"
	"context"
	"errors"
	"io"
	"iter"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"rmcsv/internal/vault"
)

// A native package contains originals, document metadata, and page assets (including ink).
// Tablet-only thumbnails and the device's per-document local state are excluded from exports.
func packageMember(name, id string) bool {
	top, _, _ := strings.Cut(name, "/")
	if top == id {
		return true
	}
	suffix, ok := strings.CutPrefix(top, id+".")
	return ok && suffix != "local" && suffix != "thumbnails" && suffix != "cache"
}

func (m *manifest) packageMembers(id string) iter.Seq[entry] {
	return func(yield func(entry) bool) {
		for _, e := range m.Entries[m.lowerBound(id):] {
			if !strings.HasPrefix(e.Path, id) {
				return
			}
			if packageMember(e.Path, id) && !yield(e) {
				return
			}
		}
	}
}

func ExportDocument(ctx context.Context, a *vault.Access, id, dest string) (*vault.Head, error) {
	dest, err := outputPath(dest)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(filepath.Ext(dest), ".rmdoc") {
		return nil, errors.New("destination must end in .rmdoc")
	}
	if _, err = os.Lstat(dest); err == nil {
		return nil, os.ErrExist
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	parent := filepath.Dir(dest)
	staged, err := os.CreateTemp(parent, ".rmcsv-export-*")
	if err != nil {
		return nil, err
	}
	original, err := staged.Stat()
	if err != nil {
		staged.Close()
		return nil, err
	}
	defer func() {
		staged.Close()
		if sameStage(staged.Name(), original) {
			_ = os.Remove(staged.Name())
		}
	}()
	h, err := WriteDocument(ctx, a, id, staged)
	if err != nil {
		return nil, err
	}
	if err = staged.Sync(); err != nil {
		return nil, err
	}
	if err = staged.Close(); err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if !sameStage(staged.Name(), original) {
		return nil, errors.New("export staging file changed")
	}
	if err = os.Link(staged.Name(), dest); err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" {
		d, err := os.Open(parent)
		if err != nil {
			return nil, err
		}
		defer d.Close()
		if err = d.Sync(); err != nil {
			return nil, err
		}
	}
	return h, nil
}

// WriteDocument writes verified native members as a ZIP. Publish the output only after this returns successfully.
func WriteDocument(ctx context.Context, a *vault.Access, id string, output io.Writer) (*vault.Head, error) {
	if !nativeID.MatchString(id) {
		return nil, errors.New("export requires a native document UUID from catalog")
	}
	h, err := verifiedTip(ctx, a)
	if err != nil {
		return nil, err
	}
	m, err := loadManifest(ctx, a, h)
	if err != nil {
		return nil, err
	}
	metadata, ok := m.find(id + ".metadata")
	if !ok {
		return nil, errors.New("document not found in this snapshot")
	}
	key := epochKey(a, m.Epoch)
	meta, raw, err := readMetadata(ctx, a, key, *metadata, nil)
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	if meta.Type != "DocumentType" {
		return nil, errors.New("only native documents can be exported")
	}
	if content, ok := m.find(id + ".content"); !ok || content.Dir {
		return nil, errors.New("document content missing")
	}
	archive := zip.NewWriter(output)
	err = visitEntryBatches(ctx, a, m.packageMembers(id), func(e entry, chunks map[string][]byte) error {
		header := &zip.FileHeader{Name: e.Path, Method: zip.Store}
		if e.Dir {
			header.Name += "/"
			header.SetMode(os.ModeDir | 0700)
		}
		w, err := archive.CreateHeader(header)
		if err != nil || e.Dir {
			return err
		}
		if e.Path == metadata.Path {
			_, err = w.Write(raw)
			return err
		}
		return downloadFile(ctx, a, key, e, w, chunks)
	})
	if err != nil {
		return nil, err
	}
	if err = archive.Close(); err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	return h, nil
}

// OriginalPDF writes the tablet's original PDF. Callers stage it privately until its full digest is verified.
func OriginalPDF(ctx context.Context, a *vault.Access, id string, out io.Writer) (*vault.Head, error) {
	if !nativeID.MatchString(id) {
		return nil, errors.New("invalid native document UUID")
	}
	h, err := verifiedTip(ctx, a)
	if err != nil {
		return nil, err
	}
	m, err := loadManifest(ctx, a, h)
	if err != nil {
		return nil, err
	}
	pdf, ok := m.find(id + ".pdf")
	if !ok || pdf.Dir {
		return nil, errors.New("document has no original PDF")
	}
	if err = downloadFile(ctx, a, epochKey(a, m.Epoch), *pdf, out, nil); err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	return h, nil
}
