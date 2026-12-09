package library

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

const captureMarker = ".rmcsv-capture-incomplete"

type CaptureSummary struct {
	Files, Directories int
	Bytes              int64
	Source             *SourceStamp
}

func equalInventory(a, b []sourceItem) bool {
	return slices.EqualFunc(a, b, func(x, y sourceItem) bool { return x.name == y.name && sameFile(x.info, y.info) })
}

func captureFile(ctx context.Context, source, out *os.Root, item sourceItem, buf []byte) (string, error) {
	f, err := out.OpenFile(filepath.FromSlash(item.name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	hash, err := readSource(ctx, source, item, buf, func(chunk []byte) error { _, e := f.Write(chunk); return e })
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return "", err
	}
	return hash, closeErr
}

// Capture verifies two reads of the source and a separate read of the destination.
// This produces a file-level export; a live acquisition has no transactional guarantee.
func Capture(ctx context.Context, source, dest string) (CaptureSummary, error) {
	var summary CaptureSummary
	input, err := os.Lstat(filepath.Clean(source))
	if err != nil {
		return summary, err
	}
	if !input.IsDir() {
		return summary, errors.New("source must be a directory and may not be a symbolic link")
	}
	src, err := filepath.Abs(source)
	if err != nil {
		return summary, err
	}
	src, err = filepath.EvalSymlinks(src)
	if err != nil {
		return summary, err
	}
	dst, err := outputPath(dest)
	if err != nil {
		return summary, err
	}
	overlap := func(a, b string) bool {
		rel, err := filepath.Rel(a, b)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	if overlap(src, dst) || overlap(dst, src) {
		return summary, errors.New("source and capture destination must be separate directory trees")
	}
	from, err := os.OpenRoot(src)
	if err != nil {
		return summary, err
	}
	defer from.Close()
	items, err := inventory(ctx, from)
	if err != nil {
		return summary, err
	}
	// Device/inode comparison catches bind-mount and case-insensitive aliases.
	parent, err := os.Open(filepath.Dir(dst))
	if err != nil {
		return summary, err
	}
	defer parent.Close()
	parentInfo, err := parent.Stat()
	if err != nil {
		return summary, err
	}
	if os.SameFile(input, parentInfo) {
		return summary, errors.New("capture destination aliases the source")
	}
	for _, item := range items {
		if item.info.IsDir() && os.SameFile(item.info, parentInfo) {
			return summary, errors.New("capture destination aliases a source directory")
		}
		if item.name == captureMarker || strings.HasPrefix(item.name, ".rmcsv-restore-incomplete-") {
			return summary, errors.New("source contains an unfinished capture or restore")
		}
	}
	if err := checkNative(from, items); err != nil {
		return summary, err
	}
	if err := os.Mkdir(dst, 0700); err != nil {
		return summary, err
	}
	to, err := os.OpenRoot(dst)
	if err != nil {
		return summary, err
	}
	defer to.Close()
	marker, err := to.OpenFile(captureMarker, os.O_EXCL|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return summary, err
	}
	if err = marker.Sync(); err != nil {
		marker.Close()
		return summary, err
	}
	if err = marker.Close(); err != nil {
		return summary, err
	}
	if runtime.GOOS != "windows" {
		if err = syncDir(to, "."); err != nil {
			return summary, err
		}
		if err = parent.Sync(); err != nil {
			return summary, fmt.Errorf("sync capture parent: %w", err)
		}
	}
	buf := sourceBuffer(items)
	defer clear(buf)
	expected := make(map[string]string, len(items))
	dirs := []string{"."}
	for _, item := range items {
		if err = ctx.Err(); err != nil {
			return summary, err
		}
		p, err := filepath.Localize(item.name)
		if err != nil {
			return summary, err
		}
		if item.info.IsDir() {
			if err := to.Mkdir(p, 0700); err != nil {
				return summary, err
			}
			dirs = append(dirs, p)
			expected[item.name] = ""
		} else {
			h, err := captureFile(ctx, from, to, item, buf)
			if err != nil {
				return summary, err
			}
			expected[item.name] = h
			summary.Files++
			summary.Bytes += item.info.Size()
		}
	}
	summary.Directories = len(dirs)
	again, err := inventory(ctx, from)
	if err != nil {
		return summary, err
	}
	if !equalInventory(items, again) {
		return summary, errors.New("source inventory changed during capture")
	}
	for _, item := range again {
		if item.info.IsDir() {
			continue
		}
		h, err := readSource(ctx, from, item, buf, nil)
		if err != nil {
			return summary, err
		}
		if expected[item.name] != h {
			return summary, errors.New("source file changed between verification reads")
		}
	}
	final, err := inventory(ctx, from)
	if err != nil {
		return summary, err
	}
	if !equalInventory(again, final) {
		return summary, errors.New("source inventory changed during verification")
	}
	// Compare the actual files opened from the destination, including membership.
	count := 0
	err = fs.WalkDir(to.FS(), ".", func(name string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if name == "." || name == captureMarker {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		hash, known := expected[name]
		if !known || (hash == "") != d.IsDir() {
			return errors.New("destination membership or type differs")
		}
		count++
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("destination file is not regular")
		}
		got, err := readSource(ctx, to, sourceItem{name, info}, buf, nil)
		if err != nil {
			return err
		}
		if hash != got {
			return errors.New("destination checksum differs")
		}
		return nil
	})
	if err != nil {
		return summary, err
	}
	if count != len(expected) {
		return summary, errors.New("destination inventory is incomplete")
	}
	if runtime.GOOS != "windows" {
		for _, p := range slices.Backward(dirs) {
			if err := syncDir(to, p); err != nil {
				return summary, err
			}
		}
	}
	if err := to.Remove(captureMarker); err != nil {
		return summary, err
	}
	if runtime.GOOS != "windows" {
		if err := syncDir(to, "."); err != nil {
			return summary, err
		}
	}
	summary.Source = &SourceStamp{root: input, items: final}
	return summary, nil
}
