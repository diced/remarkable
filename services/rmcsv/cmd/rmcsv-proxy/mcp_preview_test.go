//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/jpeg"
	"image/png"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rmcsv/internal/library"
)

func TestTabletMCPPreview(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const (
		doc     = "10000000-0000-4000-8000-000000000001"
		sheet   = "approved"
		content = doc + ".content"
		scene   = doc + "/" + sheet + ".rm"
		pdf     = doc + ".pdf"
		thumb   = doc + ".thumbnails/" + sheet + ".png"
	)
	source, err := filepath.EvalSymlinks(t.TempDir())
	check(err)
	old := time.Now().Add(-time.Hour)
	newer := old.Add(time.Minute)
	write := func(name string, data []byte, at time.Time) {
		t.Helper()
		file := filepath.Join(source, name)
		check(os.MkdirAll(filepath.Dir(file), 0700))
		check(os.WriteFile(file, data, 0600))
		check(os.Chtimes(file, at, at))
	}
	refs := make(map[string]library.NativeObject)
	original := strings.Repeat("p", 1<<20) + "signed PDF"
	for name, data := range map[string]string{
		content: `{"fileType":"pdf","pages":["approved","other"]}`,
		scene:   "signed ink",
		pdf:     original,
	} {
		hash := sha256.Sum256([]byte(data))
		refs[name] = library.NativeObject{Hash: hex.EncodeToString(hash[:]), Size: int64(len(data))}
		write(name, []byte(data), old)
	}
	var raw bytes.Buffer
	check(png.Encode(&raw, image.NewNRGBA(image.Rect(0, 0, 16, 24))))
	write(thumb, raw.Bytes(), newer)
	write(doc+".thumbnails/other.png", raw.Bytes(), newer)
	preview := tabletPreview(t.Context(), source)
	rendered := preview(doc, sheet, refs)
	imageData, err := jpeg.Decode(bytes.NewReader(rendered))
	check(err)
	r, _, _, _ := imageData.At(0, 0).RGBA()
	if imageData.Bounds() != image.Rect(0, 0, 16, 24) || r < 0xf000 {
		t.Fatal("unexpected reencoded preview")
	}
	reject := func(reason string, result []byte) {
		t.Helper()
		if result != nil {
			t.Fatalf("accepted %s", reason)
		}
	}
	reject("unapproved sheet", preview(doc, "other", refs))
	reject("path traversal", preview(doc, "../approved", refs))
	reject("non-UUID document", preview("../"+doc, sheet, refs))
	for _, name := range []string{scene, content} {
		missing := maps.Clone(refs)
		delete(missing, name)
		reject("missing verified input", preview(doc, sheet, missing))
	}
	ctx, cancel := context.WithCancel(t.Context())
	canceled := tabletPreview(ctx, source)
	cancel()
	reject("canceled refresh", canceled(doc, sheet, refs))
	// Keep the original timestamps and size when replacing a cached input.
	check(os.Rename(filepath.Join(source, pdf), filepath.Join(source, "original")))
	write(pdf, []byte(original[:len(original)-1]+"X"), old)
	reject("mismatched file hash", preview(doc, sheet, refs))
	write(pdf, []byte(original), newer.Add(time.Second))
	reject("stale thumbnail", preview(doc, sheet, refs))
	write(pdf, []byte(original), old)
	write(thumb, []byte("invalid"), newer)
	reject("not a PNG", preview(doc, sheet, refs))
	var oversized bytes.Buffer
	check(png.Encode(&oversized, image.NewGray(image.Rect(0, 0, 4097, 2))))
	write(thumb, oversized.Bytes(), newer)
	reject("oversized PNG", preview(doc, sheet, refs))
	write(thumb, raw.Bytes(), newer)
	replaceWithSymlink := func(name string) {
		t.Helper()
		file := filepath.Join(source, name)
		check(os.Rename(file, file+".real"))
		check(os.Symlink(file+".real", file))
		reject("symlink "+name, preview(doc, sheet, refs))
		check(os.Remove(file))
		check(os.Rename(file+".real", file))
	}
	for _, name := range []string{content, scene, thumb, doc, doc + ".thumbnails"} {
		replaceWithSymlink(name)
	}
	link := filepath.Join(t.TempDir(), "alias")
	check(os.Symlink(source, link))
	reject("symlink source", tabletPreview(t.Context(), link)(doc, sheet, refs))
	check(os.Link(filepath.Join(source, thumb), filepath.Join(source, "duplicate.png")))
	reject("multiple hardlinks", preview(doc, sheet, refs))
}
