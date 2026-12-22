//go:build linux || darwin

package relay

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/hpke"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"rmcsv/internal/wire"
)

type fileTransport func(*http.Request) (*http.Response, error)

func (f fileTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

const downloadURL = "https://files.oaiusercontent.com/example?sig=private"

func TestMCPRouting(t *testing.T) {
	store := &Store{}
	site := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	for _, origin := range []string{"http://notes.example", "https://notes.example/", "https://notes.example/mcp"} {
		if _, err := store.WithMCP(origin, site); err == nil {
			t.Errorf("accepted invalid MCP origin %q", origin)
		}
	}
	const origin = "https://notes.example"
	for _, tc := range []struct {
		config, url, browser string
		want                 int
	}{
		{"", origin + "/mcp", "", 204},
		{origin, origin + "/v2/", "", 204},
		{origin, origin + "/mcp", "", 401},
		{origin, "https://other.example/mcp", "", 403},
		{origin, origin + "/mcp", "https://other.example", 403},
	} {
		handler, err := store.WithMCP(tc.config, site)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", tc.url, nil)
		if tc.browser != "" {
			r.Header.Set("Origin", tc.browser)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		if rec.Code != tc.want {
			t.Errorf("%+v returned %d", tc, rec.Code)
		}
	}
}

func TestHostedChatGPT(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const origin = "https://notes.example"
	const pdf = "%PDF-1.7\nexample\n%%EOF"
	st, err := Open(t.TempDir(), randomID())
	check(err)
	defer st.Close()
	// Seed a single public revision. The service gets only the public recipient.
	pub, signer, err := ed25519.GenerateKey(nil)
	check(err)
	id := hex.EncodeToString(pub)
	readToken := randomID()
	check(st.register(id, credentials{ReadHash: tokenHash(readToken), WriteHash: randomID()}))
	head := wire.Head{Vault: id, Sequence: 1, Manifest: tokenHash("opaque")}
	message, err := head.SigningBytes()
	check(err)
	head.Signature = ed25519.Sign(signer, message)
	check(st.putObject(id, head.Manifest, strings.NewReader("opaque")))
	check(st.commit(id, head))
	recipient, err := hpke.DHKEM(ecdh.X25519()).GenerateKey()
	check(err)
	pk := recipient.PublicKey().Bytes()
	const metadata = `{"client_id":"https://chatgpt.com/oauth/client.json","redirect_uris":["https://chatgpt.com/connector_platform_oauth_redirect"],"token_endpoint_auth_method":"private_key_jwt","token_endpoint_auth_methods_supported":["none","private_key_jwt"]}`
	book, err := noteEPUB("EPUB", "Book contents")
	check(err)
	transport := fileTransport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("unexpected credentials on outbound request")
		}
		var data string
		switch r.URL.String() {
		case chatClient:
			data = metadata
		case downloadURL:
			data = pdf
		case downloadURL + "&epub=1":
			data = string(book)
		default:
			t.Error("unexpected outbound request")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
	})
	s := &mcpService{origin: origin, store: st, client: &http.Client{Transport: transport}, uploads: make(chan struct{}, 2), flows: map[string]mcpFlow{}}
	handler := s.handler(st)
	var cookie *http.Cookie
	request := func(method, path, token, body string, status int) *http.Response {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if path == "/mcp/token" {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if path == "/mcp" {
			r.Header.Set("Accept", "application/json, text/event-stream")
			r.Header.Set("MCP-Protocol-Version", "2025-06-18")
		}
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		if token == readToken {
			r.Header.Set("Origin", origin)
		}
		if cookie != nil && path == "/mcp/approve" {
			r.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		if rec.Code != status {
			t.Fatalf("%s %s: expected %d, received %d: %s", method, path, status, rec.Code, rec.Body.String())
		}
		response := rec.Result()
		if path == "/mcp" && status == http.StatusOK {
			policy := response.Header.Get("Cache-Control")
			if !strings.Contains(policy, "no-store") || !strings.Contains(policy, "no-transform") {
				t.Fatalf("unexpected MCP response cache policy %q", policy)
			}
		}
		return response
	}
	var tokens struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
	}
	challenge := request("POST", "/mcp", "", "", 401).Header.Get("WWW-Authenticate")
	if !strings.Contains(challenge, origin+"/.well-known/oauth-protected-resource/mcp") {
		t.Fatal("missing OAuth challenge")
	}
	request("GET", "/.well-known/oauth-protected-resource/mcp", "", "", 200)
	request("GET", "/.well-known/oauth-authorization-server", "", "", 200)
	signIn := func(choice chatApproval) {
		scope := connectScope
		if choice.Mode == "" {
			scope = uploadScope
		}
		t.Helper()
		verifier := randomID()
		sum := sha256.Sum256([]byte(verifier))
		q := url.Values{"resource": {origin + "/mcp"}, "client_id": {chatClient}, "response_type": {"code"}, "state": {"test-state"},
			"code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "redirect_uri": {chatCallback}, "scope": {scope}}
		auth := request("GET", "/mcp/authorize?"+q.Encode(), "", "", 303)
		consent, err := auth.Location()
		check(err)
		choice.Request, choice.Vault, choice.Recipient = consent.Query().Get("connect_chatgpt"), id, hex.EncodeToString(pk)
		approval, err := json.Marshal(choice)
		check(err)
		cookie = nil
		request("POST", "/mcp/approve", readToken, string(approval), 403)
		cookie = auth.Cookies()[0]
		if scope == uploadScope {
			// An older ChatGPT app can still ask for pdf:upload. Never
			// silently broaden its permission, even with a valid cookie.
			wider := choice
			wider.Connection, wider.Mode, wider.Expires = randomID(), "create", new(int64)
			data, err := json.Marshal(wider)
			check(err)
			var failure struct{ Error string }
			check(json.NewDecoder(request("POST", "/mcp/approve", readToken, string(data), 400).Body).Decode(&failure))
			if failure.Error != "scope_changed" {
				t.Fatal("missing specific instructions for an old plugin")
			}
		}
		var reply struct{ Redirect string }
		check(json.NewDecoder(request("POST", "/mcp/approve", readToken, string(approval), 200).Body).Decode(&reply))
		cb, err := url.Parse(reply.Redirect)
		check(err)
		if cb.Query().Get("state") != "test-state" || cb.Query().Get("iss") != origin || !strings.HasPrefix(reply.Redirect, chatCallback+"?") {
			t.Fatal("incorrect callback")
		}
		form := url.Values{"resource": {origin + "/mcp"}, "client_id": {chatClient}, "grant_type": {"authorization_code"},
			"code": {cb.Query().Get("code")}, "code_verifier": {verifier}, "redirect_uri": {chatCallback}}
		for key, value := range map[string]string{"code_verifier": randomID(), "resource": origin + "/v2", "scope": "library:read"} {
			wrong, err := url.ParseQuery(form.Encode())
			check(err)
			wrong.Set(key, value)
			request("POST", "/mcp/token", "", wrong.Encode(), 400)
		}
		check(json.NewDecoder(request("POST", "/mcp/token", "", form.Encode(), 200).Body).Decode(&tokens))
		request("POST", "/mcp/token", "", form.Encode(), 400)
	}
	signIn(chatApproval{})
	request("POST", "/mcp", readToken, "", 401)
	const list = `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`
	buf, err := io.ReadAll(request("POST", "/mcp", tokens.Access, list, 200).Body)
	check(err)
	var listing struct {
		Result struct {
			Tools []struct {
				Name        string
				InputSchema struct {
					Properties map[string]struct {
						Required   []string
						Properties map[string]struct{ Type string }
					}
				}
			}
		}
	}
	check(json.Unmarshal(buf, &listing))
	if len(listing.Result.Tools) != 1 || listing.Result.Tools[0].Name != "upload_pdf" || !bytes.Contains(buf, []byte(`"openai/fileParams":["file"]`)) {
		t.Fatalf("unexpected tools %s", buf)
	}
	file := listing.Result.Tools[0].InputSchema.Properties["file"]
	slices.Sort(file.Required)
	if !slices.Equal(file.Required, []string{"download_url", "file_id"}) {
		t.Fatalf("invalid ChatGPT file requirements %s", buf)
	}
	for _, field := range []string{"download_url", "file_id", "file_name", "mime_type"} {
		if file.Properties[field].Type != "string" {
			t.Fatalf("missing ChatGPT file property %q in %s", field, buf)
		}
	}
	const call = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"upload_pdf","arguments":{"file":{"file_id":"file-demo","download_url":"` + downloadURL + `","file_name":"Paper.pdf"},"folder":"Work/Inbox"}}}`
	buf, err = io.ReadAll(request("POST", "/mcp", tokens.Access, call, 200).Body)
	check(err)
	if !bytes.Contains(buf, []byte("queued for tablet sync")) || bytes.Contains(buf, []byte("sig=private")) {
		t.Fatalf("unexpected upload result %s", buf)
	}
	if bytes.Contains(buf, []byte("change_id")) || bytes.Contains(buf, []byte("expected_id")) {
		t.Fatal("legacy PDF-only upload exposed library tracking")
	}
	index, err := st.proposalIndexLocked(id, true)
	check(err)
	if len(index) != 1 {
		t.Fatal("expected one pending upload")
	}
	row := index[0]
	body, err := os.ReadFile(filepath.Join(st.vaultDir(id), "proposals", row.ID))
	check(err)
	for preview, box := range map[bool][]byte{true: row.Preview, false: body} {
		if !bytes.HasPrefix(box, []byte(wire.MCPPrefix)) || bytes.Contains(box, []byte("Paper")) || bytes.Contains(box, []byte("%PDF-")) {
			t.Fatal("invalid stored upload")
		}
		plain, err := hpke.Open(recipient, hpke.HKDFSHA256(), hpke.AES256GCM(), wire.MCPContext(id, row.ID, preview), box[len(wire.MCPPrefix):])
		check(err)
		n := binary.BigEndian.Uint32(plain)
		var h struct{ Name, Folder, Base, Action, Format string }
		check(json.Unmarshal(plain[4:4+n], &h))
		if h.Name != "Paper" || h.Folder != "Work/Inbox" || h.Action != "upload" || h.Format != "pdf" || h.Base != base64.StdEncoding.EncodeToString(head.Signature) {
			t.Fatal("incorrect upload details")
		}
		if (preview && len(plain) != int(n)+4) || (!preview && string(plain[4+n:]) != pdf) {
			t.Fatal("unexpected file bytes")
		}
	}
	refresh := url.Values{"resource": {origin + "/mcp"}, "client_id": {chatClient}, "grant_type": {"refresh_token"}, "refresh_token": {tokens.Refresh}}
	old := tokens.Access
	check(json.NewDecoder(request("POST", "/mcp/token", "", refresh.Encode(), 200).Body).Decode(&tokens))
	request("POST", "/mcp", old, list, 401)
	request("POST", "/mcp", tokens.Access, list, 200)
	request("POST", "/mcp/token", "", refresh.Encode(), 400)
	request("POST", "/mcp", tokens.Access, list, 401)
	signIn(chatApproval{})
	request("DELETE", "/mcp/connection?vault="+id, readToken, "", 204)
	request("POST", "/mcp", tokens.Access, list, 401)
	exerciseExpandedMCP(t, s, head, recipient, readToken, request, func(in chatApproval) (string, string) {
		signIn(in)
		return tokens.Access, tokens.Refresh
	})
}

func TestAttachmentLimits(t *testing.T) {
	for _, file := range []chatFile{
		{URL: downloadURL},
		{ID: "example", URL: downloadURL, MIME: "image/png"},
		{ID: "example", URL: "http://files.oaiusercontent.com/file"},
		{ID: "example", URL: "https://files.oaiusercontent.com.example.org/file"},
		{ID: "example", URL: "https://user@files.oaiusercontent.com/file"},
		{ID: "example", URL: "https://files.oaiusercontent.com:8080/file"},
		{ID: "example", URL: "https://127.0.0.1/file"},
		{ID: "example", URL: "file:///tmp/file"},
	} {
		_, err := downloadPDF(t.Context(), &http.Client{Transport: fileTransport(func(*http.Request) (*http.Response, error) {
			t.Fatal("invalid input triggered a download")
			return nil, nil
		})}, file)
		if err == nil {
			t.Fatal("invalid attachment accepted")
		}
	}
	for _, status := range []int{200, 302, 403, 0} {
		requests := 0
		transport := fileTransport(func(req *http.Request) (*http.Response, error) {
			requests++
			if status == 0 {
				return nil, io.ErrUnexpectedEOF
			}
			return &http.Response{
				StatusCode: status, Body: http.NoBody, ContentLength: wire.MaxProposalFile + 1,
				Header: http.Header{"Location": {"https://example.org/redirect"}},
			}, nil
		})
		_, err := downloadPDF(t.Context(), &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, chatFile{ID: "example", URL: downloadURL})
		if requests != 1 || err == nil || strings.Contains(err.Error(), "private") {
			t.Fatalf("expected a single request and a safe error for status %d", status)
		}
	}
}
