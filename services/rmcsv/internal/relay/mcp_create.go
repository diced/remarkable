package relay

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"html"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"rmcsv/internal/wire"
)

type epubInput struct {
	File   chatFile `json:"file" jsonschema:"One EPUB attached or available in this conversation."`
	Title  string   `json:"title,omitempty" jsonschema:"Document title. Defaults to the filename without .epub."`
	Folder string   `json:"folder,omitempty" jsonschema:"Existing case-sensitive folder path relative to My files, such as Work/Inbox. Omit for My files."`
}

type noteInput struct {
	Title  string `json:"title" jsonschema:"Title of the new note."`
	Text   string `json:"text" jsonschema:"Plain text up to 32 KiB in UTF-8. Use blank lines between paragraphs. Markup appears literally."`
	Folder string `json:"folder,omitempty" jsonschema:"Existing case-sensitive folder path relative to My files, such as Work/Inbox. Omit for My files."`
}

type folderInput struct {
	Title  string `json:"title" jsonschema:"Name of the new folder without slashes."`
	Folder string `json:"folder,omitempty" jsonschema:"Existing case-sensitive parent folder path relative to My files. Omit for My files."`
}

func (m *mcpService) addCreateTools(server *mcp.Server) {
	mcp.AddTool(server, chatTool("upload_epub", "Send an EPUB to reMarkable",
		"Send one EPUB (up to 64 MiB) when the user asks. Each call queues a new copy for tablet sync. Ask which file if unclear.", false, true), m.uploadEPUB)
	mcp.AddTool(server, chatTool("create_note", "Save text to reMarkable",
		"When the user asks to save a note or summary, queue it as a new reflowable EPUB for reading and annotation. Explain that the text is read-only.", false, false), m.createNote)
	mcp.AddTool(server, chatTool("create_folder", "Create a reMarkable folder",
		"When the user asks for a new folder, queue one folder for tablet sync. Wait for it to sync before adding items inside it.", false, false), m.createFolder)
}

func (m *mcpService) uploadEPUB(ctx context.Context, req *mcp.CallToolRequest, in epubInput) (*mcp.CallToolResult, uploadResult, error) {
	ctx, done, vault, grant, err := m.beginCreate(ctx, req, false)
	if err != nil {
		return nil, uploadResult{}, err
	}
	defer done()
	title := in.Title
	if title == "" {
		title = in.File.Name
		if title == "" {
			title = "Document"
		}
	}
	if len(title) >= 5 && strings.EqualFold(title[len(title)-5:], ".epub") {
		title = title[:len(title)-5]
	}
	data, err := downloadAttachment(ctx, m.client, in.File, "epub")
	if err != nil {
		return nil, uploadResult{}, err
	}
	defer clear(data)
	result, err := m.queueCreate(ctx, vault, grant, title, in.Folder, "epub", data)
	return nil, result, err
}

func (m *mcpService) createNote(ctx context.Context, req *mcp.CallToolRequest, in noteInput) (*mcp.CallToolResult, uploadResult, error) {
	ctx, done, vault, grant, err := m.beginCreate(ctx, req, false)
	if err != nil {
		return nil, uploadResult{}, err
	}
	defer done()
	data, err := noteEPUB(in.Title, in.Text)
	if err != nil {
		return nil, uploadResult{}, err
	}
	defer clear(data)
	result, err := m.queueCreate(ctx, vault, grant, in.Title, in.Folder, "epub", data)
	return nil, result, err
}

func (m *mcpService) createFolder(ctx context.Context, req *mcp.CallToolRequest, in folderInput) (*mcp.CallToolResult, uploadResult, error) {
	ctx, done, vault, grant, err := m.beginCreate(ctx, req, false)
	if err != nil {
		return nil, uploadResult{}, err
	}
	defer done()
	result, err := m.queueCreate(ctx, vault, grant, in.Title, in.Folder, "folder", nil)
	return nil, result, err
}

const maxNoteBytes = 32 << 10

func validXMLText(value string) bool {
	return utf8.ValidString(value) && !strings.ContainsFunc(value, func(r rune) bool {
		return r == '\ufffe' || r == '\uffff' || (r < ' ' && r != '\t' && r != '\r' && r != '\n')
	})
}

// Only fixed XHTML elements are generated. Blank lines separate paragraphs
// and a single line break stays visible in lists and preformatted notes.
func noteParagraphs(text string) string {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	var body strings.Builder
	paragraph := false
	for line := range strings.SplitSeq(text, "\n") {
		if strings.TrimSpace(line) == "" {
			if paragraph {
				body.WriteString("</p>")
				paragraph = false
			}
			continue
		}
		if paragraph {
			body.WriteString("<br/>")
		} else {
			body.WriteString("<p>")
			paragraph = true
		}
		body.WriteString(html.EscapeString(line))
	}
	if paragraph {
		body.WriteString("</p>")
	}
	return body.String()
}

func noteEPUB(title, text string) ([]byte, error) {
	if !wire.ValidChangeTitle(title) || !validXMLText(title) {
		return nil, errors.New("choose a title up to 512 UTF-8 bytes without slashes or control characters")
	}
	if len(text) > maxNoteBytes || !validXMLText(text) || strings.TrimSpace(text) == "" {
		return nil, errors.New("provide nonempty plain text up to 32 KiB in UTF-8")
	}
	title = html.EscapeString(title)
	const container = `<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
<rootfiles><rootfile full-path="EPUB/package.opf" media-type="application/oebps-package+xml"/></rootfiles>
</container>`
	opf := fmt.Sprintf(`<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="uid">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
<dc:identifier id="uid">urn:uuid:%s</dc:identifier><dc:title>%s</dc:title><dc:language>und</dc:language>
<meta property="dcterms:modified">%s</meta>
</metadata>
<manifest>
<item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>
<item id="note" href="note.xhtml" media-type="application/xhtml+xml"/>
</manifest>
<spine><itemref idref="note"/></spine>
</package>`, uuid.NewString(), title, time.Now().UTC().Format(time.RFC3339))
	nav := fmt.Sprintf(`<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops">
<head><title>Contents</title></head><body><nav epub:type="toc"><ol><li><a href="note.xhtml">%s</a></li></ol></nav></body>
</html>`, title)
	note := fmt.Sprintf(`<html xmlns="http://www.w3.org/1999/xhtml"><head><title>%s</title>
<style>body{line-height:1.45}h1{font-size:1.5em}p{margin:0 0 .9em;white-space:pre-wrap}</style></head>
<body><h1>%s</h1>%s</body></html>`, title, title, noteParagraphs(text))

	var book bytes.Buffer
	z := zip.NewWriter(&book)
	// EPUB requires the first local header to contain an uncompressed
	// mimetype entry without extra fields. Include its length and checksum.
	const media = "application/epub+zip"
	first, err := z.CreateRaw(&zip.FileHeader{
		Name: "mimetype", Method: zip.Store, ReaderVersion: 20, CreatorVersion: 20,
		CRC32: crc32.ChecksumIEEE([]byte(media)), CompressedSize64: uint64(len(media)), UncompressedSize64: uint64(len(media)),
	})
	if err != nil {
		return nil, err
	}
	if _, err := io.WriteString(first, media); err != nil {
		return nil, err
	}
	for _, part := range []struct{ path, content string }{
		{"META-INF/container.xml", container},
		{"EPUB/package.opf", opf},
		{"EPUB/nav.xhtml", nav},
		{"EPUB/note.xhtml", note},
	} {
		w, err := z.Create(part.path)
		if err != nil {
			return nil, err
		}
		if _, err := io.WriteString(w, part.content); err != nil {
			return nil, err
		}
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return book.Bytes(), nil
}
