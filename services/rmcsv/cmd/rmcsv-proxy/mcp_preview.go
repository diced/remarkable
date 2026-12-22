//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
	"rmcsv/internal/library"
	"rmcsv/internal/wire"
)

var previewSheetID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,120}$`)

const previewFlags = unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC | unix.O_NOCTTY

// Walk each component through an anchored directory descriptor. A rename or
// symlink swap must never redirect a signed input or a tablet-only thumbnail.
func previewOpenAt(dir int, name string, directory bool) int {
	if !fs.ValidPath(name) || name == "." {
		return -1
	}
	current := dir
	for {
		part, rest, more := strings.Cut(name, "/")
		flags := previewFlags
		if more || directory {
			flags |= unix.O_DIRECTORY
		}
		fd, err := unix.Openat(current, part, flags, 0)
		if current != dir {
			unix.Close(current)
		}
		if err != nil {
			return -1
		}
		if !more {
			return fd
		}
		current, name = fd, rest
	}
}

func previewRoot(source string) int {
	if !path.IsAbs(source) || source == "/" {
		return -1
	}
	root, err := unix.Open("/", previewFlags|unix.O_DIRECTORY, 0)
	if err != nil {
		return -1
	}
	defer unix.Close(root)
	return previewOpenAt(root, strings.TrimPrefix(source, "/"), true)
}

func previewFile(root int, name string) (*os.File, unix.Stat_t) {
	fd := previewOpenAt(root, name, false)
	var info unix.Stat_t
	if fd < 0 {
		return nil, info
	}
	if unix.Fstat(fd, &info) != nil || info.Mode&unix.S_IFMT != unix.S_IFREG || info.Nlink != 1 || info.Size <= 0 {
		unix.Close(fd)
		return nil, info
	}
	return os.NewFile(uintptr(fd), name), info
}

func unchangedPreview(root int, name string, old unix.Stat_t) bool {
	file, info := previewFile(root, name)
	if file == nil {
		return false
	}
	file.Close()
	return samePreviewFile(info, old)
}

func samePreviewFile(info, old unix.Stat_t) bool {
	return info.Dev == old.Dev && info.Ino == old.Ino && info.Size == old.Size &&
		info.Ctim == old.Ctim && info.Mtim == old.Mtim
}

func verifyPreviewSource(ctx context.Context, file *os.File, ref library.NativeObject) bool {
	sum := sha256.New()
	remaining := ref.Size
	for remaining > 0 {
		if ctx.Err() != nil {
			return false
		}
		n, err := io.CopyN(sum, file, min(remaining, 1<<20))
		if err != nil {
			return false
		}
		remaining -= n
	}
	return hex.EncodeToString(sum.Sum(nil)) == ref.Hash
}

func previewJPEG(raw []byte) []byte {
	cfg, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 4096 || cfg.Height > 4096 || cfg.Width*cfg.Height > 4000000 {
		return nil
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	// Flatten transparency on paper and discard all original PNG metadata.
	canvas := image.NewRGBA(img.Bounds())
	draw.Draw(canvas, canvas.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(canvas, canvas.Bounds(), img, image.Point{}, draw.Over)
	var buf bytes.Buffer
	if jpeg.Encode(&buf, canvas, &jpeg.Options{Quality: 85}) != nil || buf.Len() > 1<<20 {
		return nil
	}
	return buf.Bytes()
}

// A cached PNG is a lower-resolution fallback, never an authority for the
// page selection. Only refresh the approved scene when the signed inputs
// are present locally, unchanged and older than its specific preview.
func tabletPreview(ctx context.Context, source string) library.MCPPreview {
	if source == "" || ctx.Err() != nil {
		return nil
	}
	// Several selected sheets can reference the same large PDF. Reuse its
	// verification only within this refresh, checking inode and both clocks
	// each time before and after converting the preview.
	type verifiedFile struct {
		info unix.Stat_t
		hash string
	}
	var verified sync.Map
	return func(doc, sheet string, files map[string]library.NativeObject) []byte {
		if ctx.Err() != nil || !documentUUID.MatchString(doc) || !previewSheetID.MatchString(sheet) ||
			len(files) > 256 || files[doc+".content"].Size <= 0 {
			return nil
		}
		root := previewRoot(source)
		if root < 0 {
			return nil
		}
		defer unix.Close(root)
		thumb := doc + ".thumbnails/" + sheet + ".png"
		file, stamp := previewFile(root, thumb)
		if file == nil {
			return nil
		}
		defer file.Close()
		if stamp.Size > 8<<20 || stamp.Mtim.Nano() > time.Now().UnixNano() {
			return nil
		}
		inputs := make(map[string]unix.Stat_t, len(files)+1)
		inputs[thumb] = stamp
		var scene bool
		var remaining int64 = 160 << 20
		for name, ref := range files {
			if ctx.Err() != nil || !wire.ValidMCPFile(doc, name) || !wire.ValidID(ref.Hash) || ref.Size <= 0 || ref.Size > remaining {
				return nil
			}
			remaining -= ref.Size
			if path.Ext(name) == ".rm" {
				if scene || path.Base(name) != sheet+".rm" {
					return nil
				}
				scene = true
			}
			f, info := previewFile(root, name)
			if f == nil {
				return nil
			}
			ok := info.Size == ref.Size && info.Mtim.Nano() < stamp.Mtim.Nano()
			if ok {
				value, _ := verified.Load(name)
				prior, found := value.(verifiedFile)
				if !found || prior.hash != ref.Hash || !samePreviewFile(info, prior.info) {
					ok = verifyPreviewSource(ctx, f, ref)
					if ok && ref.Size > 1<<20 {
						verified.Store(name, verifiedFile{info, ref.Hash})
					}
				}
			}
			f.Close()
			if !ok {
				return nil
			}
			inputs[name] = info
		}
		if !scene || ctx.Err() != nil {
			return nil
		}
		raw := make([]byte, stamp.Size)
		defer clear(raw)
		if _, err := io.ReadFull(file, raw); err != nil {
			return nil
		}
		result := previewJPEG(raw)
		if result == nil {
			return nil
		}
		// Re-open from the configured source after conversion to catch file
		// or directory replacements while the tablet was saving a page.
		latest := previewRoot(source)
		if latest < 0 {
			clear(result)
			return nil
		}
		defer unix.Close(latest)
		for name, before := range inputs {
			if ctx.Err() != nil || !unchangedPreview(latest, name, before) {
				clear(result)
				return nil
			}
		}
		return result
	}
}
