package relay

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"rmcsv/internal/wire"
)

func TestNoteEPUB(t *testing.T) {
	const title = `A & B <Notes> "Résumé"`
	const text = "\nFirst line\r\nSecond line\r\n \r\n</p><script>alert('x')</script> & 你好\r"
	data, err := noteEPUB(title, text)
	if err != nil {
		t.Fatal(err)
	}
	if !wire.ValidEPUB(data) {
		t.Fatal("generated book did not pass tablet validation")
	}
	book, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	first := book.File[0]
	if first.Name != "mimetype" || first.Method != zip.Store || len(first.Extra) != 0 {
		t.Fatal("mimetype must be stored uncompressed as the first file")
	}
	readXML := func(name string, into any) {
		t.Helper()
		b, err := fs.ReadFile(book, name)
		if err != nil {
			t.Fatal(err)
		}
		if err := xml.Unmarshal(b, into); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	var container struct {
		Root struct {
			Path string `xml:"full-path,attr"`
		} `xml:"rootfiles>rootfile"`
	}
	readXML("META-INF/container.xml", &container)
	var pkg struct {
		XMLName  xml.Name `xml:"http://www.idpf.org/2007/opf package"`
		Title    string   `xml:"metadata>title"`
		UID      string   `xml:"metadata>identifier"`
		Language string   `xml:"metadata>language"`
		Modified string   `xml:"metadata>meta"`
		Items    []struct {
			ID         string `xml:"id,attr"`
			Href       string `xml:"href,attr"`
			Properties string `xml:"properties,attr"`
		} `xml:"manifest>item"`
		Spine struct {
			Ref string `xml:"idref,attr"`
		} `xml:"spine>itemref"`
	}
	readXML(container.Root.Path, &pkg)
	if pkg.Title != title || pkg.Language == "" || !strings.HasPrefix(pkg.UID, "urn:uuid:") {
		t.Fatal("incomplete package metadata")
	}
	if _, err := uuid.Parse(pkg.UID); err != nil {
		t.Fatal(err)
	}
	if _, err := time.Parse("2006-01-02T15:04:05Z", pkg.Modified); err != nil {
		t.Fatal(err)
	}
	var navPath, contentPath string
	for _, item := range pkg.Items {
		if item.Properties == "nav" {
			navPath = item.Href
		}
		if item.ID == pkg.Spine.Ref {
			contentPath = item.Href
		}
	}
	var nav struct {
		Link struct {
			Target string `xml:"href,attr"`
			Label  string `xml:",chardata"`
		} `xml:"body>nav>ol>li>a"`
	}
	readXML("EPUB/"+navPath, &nav)
	if nav.Link.Target != contentPath || nav.Link.Label != title {
		t.Fatal("navigation does not identify the note in the spine")
	}
	var note struct {
		XMLName    xml.Name `xml:"http://www.w3.org/1999/xhtml html"`
		Heading    string   `xml:"body>h1"`
		Paragraphs []struct {
			Text   string     `xml:",chardata"`
			Breaks []struct{} `xml:"br"`
		} `xml:"body>p"`
	}
	readXML("EPUB/"+contentPath, &note)
	if note.Heading != title || len(note.Paragraphs) != 2 ||
		note.Paragraphs[0].Text != "First lineSecond line" || len(note.Paragraphs[0].Breaks) != 1 ||
		note.Paragraphs[1].Text != "</p><script>alert('x')</script> & 你好" {
		t.Fatalf("paragraphs or escaped text do not match: %+v", note)
	}
}

func TestNoteValidation(t *testing.T) {
	for _, in := range []noteInput{
		{Title: " ", Text: "abc"},
		{Title: "a/b", Text: "abc"},
		{Title: "a\uffff", Text: "abc"},
		{Title: "abc", Text: " \r\n\t"},
		{Title: "abc", Text: "a\x00b"},
		{Title: "abc", Text: "\xff"},
		{Title: "abc", Text: strings.Repeat("é", maxNoteBytes/2+1)},
	} {
		if _, err := noteEPUB(in.Title, in.Text); err == nil {
			t.Error("accepted an invalid title or note")
		}
	}
	if _, err := noteEPUB("Boundary", strings.Repeat("é", maxNoteBytes/2)); err != nil {
		t.Fatalf("valid 32 KiB note: %v", err)
	}
}
