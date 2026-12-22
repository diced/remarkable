//go:build linux || darwin

package relay

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rmcsv/internal/wire"
)

func TestMCPMissingPageDescriptor(t *testing.T) {
	book, err := noteEPUB("Plan", "Read chapter three")
	if err != nil {
		t.Fatal(err)
	}
	m, h, token, id := benchMCPFixture(t, 2, false, func(d *chatDocument, add func(string, []byte)) {
		d.Files = nil
		if d.Title == "Notebook 1" {
			d.Kind = "pdf"
			add(d.ID+".pdf", []byte("%PDF-1.7\nexample\n%%EOF"))
		} else {
			d.Kind = "epub"
			add(d.ID+".epub", book)
		}
	})
	status := structuredCall[syncResult](t, h, token, "get_sync_status", syncInput{})
	found := structuredCall[searchResults](t, h, token, "search_library", searchInput{SharedPagesOnly: true})
	if status.Available != 1 || found.Total != 1 || len(found.Items) != 1 || found.Items[0].Availability != "epub_text" {
		t.Fatalf("catalog and status disagree about readable documents: %+v, %+v", found, status)
	}
	info := structuredCall[documentInfo](t, h, token, "get_document_info", documentInfoInput{ID: id})
	if info.Document.Availability != "unavailable" || info.Document.AllPages {
		t.Fatalf("offered PDF without its native page list: %+v", info)
	}
	for _, tool := range []string{"read_pages", "export_pdf"} {
		if _, ok := benchMCPCall(h, token, tool, map[string]any{"id": id, "pages": []int{1}}); ok {
			t.Errorf("%s opened a PDF without a descriptor", tool)
		}
	}
	search := structuredCall[contentResults](t, h, token, "search_content", contentSearchInput{ID: id, Query: "example"})
	if !search.Partial || search.Documents != 0 || len(search.Warnings) == 0 {
		t.Fatalf("missing document omitted without warning: %+v", search)
	}
	text, ok := benchMCPCall(h, token, "read_pages", pageInput{ID: found.Items[0].ID, Mode: "ocr"})
	if !ok || !bytes.Contains(text, []byte("Read chapter three")) {
		t.Fatal("an unconverted EPUB should still be readable")
	}
	m.cache.mu.Lock()
	defer m.cache.mu.Unlock()
	if m.cache.workers != nil {
		t.Fatal("started a page renderer without a descriptor")
	}
}

func exerciseExpandedMCP(t *testing.T, m *mcpService, head wire.Head, recipient hpke.PrivateKey, reader string,
	request func(string, string, string, string, int) *http.Response, signIn func(chatApproval) (string, string)) {
	t.Helper()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	marshal := func(v any) string { t.Helper(); b, err := json.Marshal(v); check(err); return string(b) }
	read := func(r *http.Response) string {
		t.Helper()
		defer r.Body.Close()
		b, err := io.ReadAll(r.Body)
		check(err)
		return string(b)
	}
	const folder = "31000000-0000-4000-8000-000000000001"
	const item = "31000000-0000-4000-8000-000000000002"
	vault := head.Vault
	path := "/mcp/connection?vault=" + vault
	const list = `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`
	access, _ := signIn(chatApproval{Mode: "create", Connection: randomID(), Expires: new(time.Now().Add(90 * 24 * time.Hour).Unix())})
	tools := read(request("POST", "/mcp", access, list, 200))
	for _, tool := range []string{"create_note", "create_folder", "upload_epub", "upload_pdf"} {
		if !strings.Contains(tools, `"name":"`+tool+`"`) {
			t.Fatalf("missing %s", tool)
		}
	}
	if strings.Contains(tools, "read_pages") || strings.Contains(tools, "search_library") ||
		strings.Contains(tools, "search_content") || strings.Contains(tools, "get_document_info") || strings.Contains(tools, "export_pdf") {
		t.Fatal("create-only connection exposed library tools")
	}
	call := func(name string, args map[string]any, success bool) string {
		t.Helper()
		body := marshal(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
		out := read(request("POST", "/mcp", access, body, 200))
		if bad := strings.Contains(out, `"isError":true`) || strings.Contains(out, `"error":`); bad == success {
			t.Fatalf("unexpected result for %s: %.500s", name, out)
		}
		return out
	}
	call("search_library", map[string]any{}, false)
	call("create_note", map[string]any{"title": "Notes", "text": "Grüße & 你好", "folder": "Work"}, true)
	if body := call("create_folder", map[string]any{"title": "Trips"}, true); strings.Contains(body, "change_id") || strings.Contains(body, "expected_id") {
		t.Fatal("create-only connection exposed library tracking")
	}
	call("upload_epub", map[string]any{"file": chatFile{ID: "demo", URL: downloadURL + "&epub=1", MIME: "application/epub+zip", Name: "Book.epub"}}, true)
	call("create_folder", map[string]any{"title": "../Bad"}, false)
	call("upload_epub", map[string]any{"file": chatFile{ID: "file", URL: downloadURL}}, false)

	var photo bytes.Buffer
	check(jpeg.Encode(&photo, image.NewGray(image.Rect(0, 0, 12, 12)), nil))
	snap := chatSnapshot{Base: base64.StdEncoding.EncodeToString(head.Signature), Created: time.Now().UnixMilli(), Documents: []chatDocument{
		{ID: folder, Kind: "folder", Title: "Work"},
		{ID: item, Parent: folder, Folder: "Work", Kind: "notebook", Title: "Research Notes", Pinned: true, PageCount: 5, Pages: []chatPage{{Number: 2, JPEG: photo.Bytes()}}},
	}}
	var key []byte
	var choice chatApproval
	seal := func() []byte {
		hash := sha256.Sum256(append([]byte("rmcsv/v2/chatgpt/snapshot-key"), key...))
		block, err := aes.NewCipher(hash[:])
		check(err)
		aead, err := cipher.NewGCMWithRandomNonce(block)
		check(err)
		return aead.Seal(nil, nil, []byte(marshal(snap)), []byte("rmcsv/v2/chatgpt/snapshot/"+vault+"/"+choice.Connection))
	}
	share := func(mode string) chatApproval {
		key = make([]byte, 32)
		rand.Read(key)
		choice = chatApproval{Mode: mode, Connection: randomID(), Capability: hex.EncodeToString(key), Expires: new(int64)}
		choice.Snapshot = seal()
		return choice
	}
	access, _ = signIn(share("catalog"))
	tools = read(request("POST", "/mcp", access, list, 200))
	if !strings.Contains(tools, "search_library") || strings.Contains(tools, "move_item") {
		t.Fatal("unexpected catalog permissions")
	}
	call("rename_item", map[string]any{"id": item, "title": "Updated"}, false)
	found := call("search_library", map[string]any{"query": "RESEARCH", "favorites_only": true, "shared_pages_only": true}, true)
	if !strings.Contains(found, "Research Notes") || !strings.Contains(found, `"shared_pages":[2]`) || strings.Contains(found, "jpeg") {
		t.Fatal("search failed to return just the requested metadata")
	}
	page := call("read_pages", map[string]any{"id": item, "pages": []int{2}}, true)
	if !strings.Contains(page, base64.StdEncoding.EncodeToString(photo.Bytes())) || !strings.Contains(page, "Image captured "+isoTime(snap.Created)) {
		t.Fatal("wrong JPEG or missing manual capture time")
	}
	call("read_pages", map[string]any{"id": item, "pages": []int{1}}, false)
	call("read_pages", map[string]any{"id": item, "pages": []int{2, 2}}, false)
	call("read_pages", map[string]any{"id": item, "page_range": "2", "mode": "ocr"}, false)
	call("search_content", map[string]any{"query": "Research"}, false)
	if info := call("get_document_info", map[string]any{"id": item}, true); !strings.Contains(info, `"shared_pages":[2]`) || strings.Contains(info, "annotated_pages") || strings.Contains(info, base64.StdEncoding.EncodeToString(photo.Bytes())) {
		t.Fatal("selected images metadata exceeded its scope")
	}
	call("get_document_info", map[string]any{"id": folder}, false)
	call("export_pdf", map[string]any{"id": item, "pages": []int{2}, "annotated_only": true}, false)
	call("read_pages", map[string]any{"id": item, "pages": []int{2}, "context_pages": 1}, false)
	call("export_pdf", map[string]any{"id": item}, false)
	call("export_pdf", map[string]any{"id": item, "page_range": "1-2"}, false)
	if os.Getenv("RMCSV_MCP_RENDERER_DIR") != "" {
		body := call("export_pdf", map[string]any{"id": item, "pages": []int{2}, "delivery": "inline"}, true)
		if !strings.Contains(body, `"blob":"JVBER`) || !strings.Contains(body, `"source":"saved_images"`) || strings.Contains(body, "/mcp/exports/") {
			t.Fatal("selected-only inline export was not an embedded PDF")
		}
	}
	call("list_folder", map[string]any{"folder_id": item}, false)
	if body := call("list_folder", map[string]any{"folder_id": folder}, true); !strings.Contains(body, item) || !strings.Contains(body, `"total":1`) {
		t.Fatal("folder filter failed")
	}
	oldAccess := access
	var refresh string
	captured := snap.Created - time.Hour.Milliseconds()
	snap.Documents[1].Pages[0].Captured = captured
	snap.Documents[1].Pages[0].Preview = true
	choice = share("organize")
	choice.AutoProof = randomID()
	access, refresh = signIn(choice)
	request("POST", "/mcp", oldAccess, list, 401)
	tools = read(request("POST", "/mcp", access, list, 200))
	if !strings.Contains(tools, "move_item") || strings.Contains(tools, "delete_item") {
		t.Fatal("unexpected organization permissions")
	}
	status := read(request("GET", path, reader, "", 200))
	if !strings.Contains(status, `"expires":0`) || !strings.Contains(status, `"auto":true`) || strings.Contains(status, choice.AutoProof) {
		t.Fatal("unexpected connection status")
	}
	g, err := m.loadGrant(vault)
	check(err)
	record, err := os.ReadFile(m.grantPath(vault))
	check(err)
	sealed, err := os.ReadFile(m.snapshotPath(vault, g.SnapshotID))
	check(err)
	if bytes.Contains(record, []byte(choice.Capability)) || bytes.Contains(record, []byte(base64.StdEncoding.EncodeToString(key))) || bytes.Contains(sealed, []byte("Research")) {
		t.Fatal("unexpected plaintext on volume")
	}
	form := url.Values{"resource": {m.resource()}, "client_id": {chatClient}, "grant_type": {"refresh_token"}, "refresh_token": {refresh}}
	var tokens struct {
		Access string `json:"access_token"`
	}
	check(json.NewDecoder(request("POST", "/mcp/token", "", form.Encode(), 200).Body).Decode(&tokens))
	access = tokens.Access
	page = call("read_pages", map[string]any{"id": item, "pages": []int{2}}, true)
	if !strings.Contains(page, "Image captured "+isoTime(captured)) || !strings.Contains(page, "saved preview") || !strings.Contains(page, isoTime(snap.Created)) {
		t.Fatal("preview provenance missing")
	}
	call("move_item", map[string]any{"id": folder, "folder_id": folder}, false)
	call("rename_item", map[string]any{"id": item, "title": "Meetings"}, true)
	call("move_item", map[string]any{"id": item, "folder_id": "root"}, true)
	call("set_favorite", map[string]any{"id": item, "favorite": false}, true)
	call("set_favorite", map[string]any{"id": randomID(), "favorite": true}, false)
	if body := call("get_sync_status", map[string]any{}, true); !strings.Contains(body, `"pending_changes":7`) || !strings.Contains(body, `"auto_refresh":true`) {
		t.Fatalf("unexpected queue: %s", body)
	}

	rows, err := m.store.proposalIndexLocked(vault, true)
	check(err)
	if len(rows) != 7 {
		t.Fatalf("got %d queued changes", len(rows))
	}
	var edits, epubs int
	for _, row := range rows {
		box, err := os.ReadFile(filepath.Join(m.store.vaultDir(vault), "proposals", row.ID))
		check(err)
		plain, err := hpke.Open(recipient, hpke.HKDFSHA256(), hpke.AES256GCM(), wire.MCPContext(vault, row.ID, false), box[len(wire.MCPPrefix):])
		check(err)
		n := binary.BigEndian.Uint32(plain)
		var fields struct {
			Action, Format, Parent, Name, Base, Document string
			Favorite                                     *bool
			Authorization                                wire.MCPAuthorization
		}
		check(json.Unmarshal(plain[4:4+n], &fields))
		if fields.Format == "epub" {
			if !wire.ValidEPUB(plain[4+n:]) {
				t.Fatal("invalid queued EPUB")
			}
			epubs++
		}
		if fields.Document != "" {
			a := fields.Authorization
			if fields.Base != snap.Base || fields.Document != item || a.Connection != choice.Connection || a.MAC != wire.MCPActionMAC(key, vault, row.ID, fields.Base, fields.Action, item, fields.Parent, fields.Name, fields.Favorite) {
				t.Fatal("missing or invalid delegated permission")
			}
			edits++
		}
	}
	if edits != 3 || epubs != 2 {
		t.Fatal("missing updates or notes")
	}
	snap.Documents[1].Pages = nil
	snap.Base = base64.StdEncoding.EncodeToString(make([]byte, 64))
	updated := seal()
	request("PUT", path, reader, marshal(map[string]any{"connection": randomID(), "snapshot": updated}), 409)
	request("PUT", path, reader, marshal(map[string]any{"connection": choice.Connection, "snapshot": updated, "autoProof": "invalid"}), 400)
	request("PUT", path, reader, marshal(map[string]any{"connection": choice.Connection, "snapshot": updated}), 204)
	if body := call("get_sync_status", map[string]any{}, true); !strings.Contains(body, `"auto_refresh":false`) || !strings.Contains(body, "Refresh the shared catalog") {
		t.Fatal("missing manual refresh guidance")
	}
	call("read_pages", map[string]any{"id": item, "pages": []int{2}}, false)
	if _, err := os.Stat(m.snapshotPath(vault, g.SnapshotID)); !os.IsNotExist(err) {
		t.Fatal("old page snapshot retained")
	}
	request("DELETE", path, reader, "", 204)
	request("POST", "/mcp", access, list, 401)
	matches, err := filepath.Glob(filepath.Join(m.store.vaultDir(vault), "chatgpt-*.share"))
	check(err)
	if len(matches) != 0 {
		t.Fatal("disconnect left shared pages on disk")
	}
}

func TestChatAccessDuration(t *testing.T) {
	m := &mcpService{origin: "https://notes.example"}
	in := chatApproval{Mode: "create", Connection: randomID(), Recipient: randomID()}
	if _, err := m.approvedGrant(in); err == nil {
		t.Fatal("missing duration was treated as unlimited")
	}
	for _, days := range []int{0, 30, 90, 365, -1, 400} {
		var until int64
		if days != 0 {
			until = time.Now().Add(time.Duration(days) * 24 * time.Hour).Unix()
		}
		in.Expires = &until
		g, err := m.approvedGrant(in)
		if days < 0 || days > 366 {
			if err == nil {
				t.Errorf("accepted %d days", days)
			}
		} else if err != nil || g.expires() != until {
			t.Errorf("failed to respect %d days", days)
		}
	}
}

func TestAutoRefreshRequiresSharing(t *testing.T) {
	m := &mcpService{}
	for _, in := range []chatApproval{
		{AutoProof: randomID()},
		{AutoProof: randomID(), Mode: "create", Connection: randomID(), Expires: new(int64)},
	} {
		if _, err := m.approvedGrant(in); err == nil {
			t.Fatal("accepted automatic sharing without a catalog")
		}
	}
}
