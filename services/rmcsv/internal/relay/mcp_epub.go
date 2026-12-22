package relay

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"net/url"
	"path"
	"strings"

	"rmcsv/internal/wire"
)

var errEPUBText = errors.New("no readable EPUB text found. Sync the book with its tablet PDF for page images")

// Before xochitl produces a paginated PDF, follow the EPUB spine. Ignore
// navigation, styles, scripts and external resources. Bound repeated references
// independently of the archive's expansion limit.
func epubText(data []byte) ([]string, error) {
	files, err := wire.CheckedArchive(data)
	if err != nil {
		return nil, errEPUBText
	}
	members := make(map[string]*zip.File)
	for _, f := range files {
		members[f.Name] = f
	}
	budget := uint64(16 << 20)
	read := func(name string) []byte {
		f := members[name]
		if f == nil || f.UncompressedSize64 > budget {
			return nil
		}
		budget -= f.UncompressedSize64
		b, err := wire.ReadArchiveMember(f, 4<<20)
		if err != nil {
			return nil
		}
		return b
	}
	var container struct {
		Roots []struct {
			Path string `xml:"full-path,attr"`
		} `xml:"rootfiles>rootfile"`
	}
	if xml.Unmarshal(read("META-INF/container.xml"), &container) != nil || len(container.Roots) == 0 {
		return nil, errEPUBText
	}
	name := container.Roots[0].Path
	var pkg struct {
		Items []struct {
			ID   string `xml:"id,attr"`
			Href string `xml:"href,attr"`
			Type string `xml:"media-type,attr"`
		} `xml:"manifest>item"`
		Spine []struct {
			ID string `xml:"idref,attr"`
		} `xml:"spine>itemref"`
	}
	if xml.Unmarshal(read(name), &pkg) != nil || len(pkg.Spine) > 20000 {
		return nil, errEPUBText
	}
	chapters := map[string]string{}
	for _, item := range pkg.Items {
		if item.Type != "application/xhtml+xml" && item.Type != "text/html" {
			continue
		}
		ref, err := url.Parse(item.Href)
		if err == nil && !ref.IsAbs() && ref.Host == "" && !strings.HasPrefix(ref.Path, "/") {
			chapters[item.ID] = path.Join(path.Dir(name), ref.Path)
		}
	}
	var sections []string
	for _, entry := range pkg.Spine {
		file, ok := chapters[entry.ID]
		if !ok {
			continue
		}
		raw := read(file)
		if raw == nil {
			return nil, errEPUBText
		}
		d := xml.NewDecoder(bytes.NewReader(raw))
		d.Strict = false
		d.Entity = xml.HTMLEntity
		var part strings.Builder
		body := false
		for {
			tok, err := d.Token()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, errEPUBText
			}
			switch t := tok.(type) {
			case xml.StartElement:
				switch strings.ToLower(t.Name.Local) {
				case "body":
					body = true
				case "script", "style", "head", "svg":
					if d.Skip() != nil {
						return nil, errEPUBText
					}
				case "br", "p", "li", "div", "h1", "h2", "h3":
					part.WriteByte('\n')
				}
			case xml.CharData:
				if body {
					part.Write(t)
				}
			case xml.EndElement:
				if strings.EqualFold(t.Name.Local, "body") {
					body = false
				}
			}
		}
		clear(raw)
		text := strings.TrimSpace(part.String())
		for len(text) > 0 {
			n := min(len(text), 8192)
			for n < len(text) && text[n]&0xc0 == 0x80 {
				n--
			}
			sections = append(sections, text[:n])
			if len(sections) > 20000 {
				return nil, errEPUBText
			}
			text = text[n:]
		}
	}
	if len(sections) == 0 {
		return nil, errEPUBText
	}
	return sections, nil
}
