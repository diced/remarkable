package wire

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"path"
	"strings"
	"unicode"
)

// CheckedArchive enforces common archive size, path and member constraints
// before either an EPUB import or native document extraction.
func CheckedArchive(payload []byte) ([]*zip.File, error) {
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

func ReadArchiveMember(f *zip.File, limit uint64) ([]byte, error) {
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

// ValidEPUB inspects the container without expanding the book.
func ValidEPUB(data []byte) bool {
	if len(data) == 0 || len(data) > MaxProposalFile {
		return false
	}
	files, err := CheckedArchive(data)
	if err != nil {
		return false
	}
	var mime, container bool
	for _, f := range files {
		switch f.Name {
		case "mimetype":
			b, err := ReadArchiveMember(f, 20)
			mime = err == nil && string(b) == "application/epub+zip"
		case "META-INF/container.xml":
			container = f.Mode().IsRegular() && f.UncompressedSize64 > 0
		}
	}
	return mime && container
}
