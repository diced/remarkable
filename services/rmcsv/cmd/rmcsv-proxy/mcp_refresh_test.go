//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rmcsv/internal/library"
	"rmcsv/internal/relay"
	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

type metadataTransport struct{}

func (metadataTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.String() != "https://chatgpt.com/oauth/client.json" {
		return nil, io.ErrUnexpectedEOF
	}
	const metadata = `{"client_id":"https://chatgpt.com/oauth/client.json","redirect_uris":["https://chatgpt.com/connector_platform_oauth_redirect"],"token_endpoint_auth_method":"none"}`
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(metadata))}, nil
}

// Exercise the real writer and OAuth handlers together, including the first
// empty selection, a subsequent native change and a token-authenticated read.
// Set RMCSV_MCP_RENDERER_DIR to the built site directory to test page images.
func TestMCPAutomaticSync(t *testing.T) {
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const origin = "https://notes.example"
	const book = "10000000-0000-4000-8000-000000000001"
	const client = "https://chatgpt.com/oauth/client.json"
	const callback = "https://chatgpt.com/connector_platform_oauth_redirect"
	token := strings.Repeat("a", 64)
	st, err := relay.Open(t.TempDir(), token)
	check(err)
	defer st.Close()
	handler, err := st.WithMCP(origin, st)
	check(err)
	server := httptest.NewServer(handler)
	defer server.Close()
	o, err := vault.NewOwner(server.URL)
	check(err)
	check(library.Register(ctx, o, token))
	state, source := filepath.Join(t.TempDir(), "owner"), t.TempDir()
	check(os.Chmod(filepath.Dir(state), 0700))
	check(vault.Create(state, o))
	check(os.WriteFile(filepath.Join(source, book+".metadata"), []byte(`{"visibleName":"Test book","type":"DocumentType"}`), 0600))
	check(os.WriteFile(filepath.Join(source, book+".content"), []byte(`{"pageCount":90,"fileType":"notebook"}`), 0600))
	check(library.Publish(ctx, o, state, source))
	backend, err := openNativeBackend(state, source)
	check(err)
	backend.shareWake = make(chan struct{}, 1)
	_, err = backend.Head(ctx)
	check(err)
	var cookie *http.Cookie
	request := func(method, path, token, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, strings.NewReader(body))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		if token == o.ReadToken {
			r.Header.Set("Origin", origin)
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		r.Header.Set("Content-Type", "application/json")
		if path == "/mcp/token" {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if path == "/mcp" {
			r.Header.Set("Accept", "application/json, text/event-stream")
			r.Header.Set("MCP-Protocol-Version", "2025-06-18")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		if rec.Code != want {
			t.Fatalf("got HTTP %d, want %d", rec.Code, want)
		}
		return rec
	}
	verifier := strings.Repeat("c", 64)
	hash := sha256.Sum256([]byte(verifier))
	params := url.Values{"client_id": {client}, "redirect_uri": {callback}, "resource": {origin + "/mcp"}, "scope": {"rmcsv:connect"}, "response_type": {"code"}, "state": {"abc"}, "code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(hash[:])}}
	start := func() string {
		t.Helper()
		// Avoid external metadata requests in this disposable sign-in.
		previous := http.DefaultTransport
		http.DefaultTransport = metadataTransport{}
		defer func() { http.DefaultTransport = previous }()
		res := request("GET", "/mcp/authorize?"+params.Encode(), "", "", 303).Result()
		cookie = res.Cookies()[0]
		loc, err := res.Location()
		check(err)
		return loc.Query().Get("connect_chatgpt")
	}
	id := start()
	// A second authorization in the same browser must not erase this one.
	start()
	conn := strings.Repeat("d", 64)
	derive := func(purpose string) []byte {
		key, err := hkdf.Key(sha256.New, o.Key, []byte(o.Vault), "rmcsv/v2/chatgpt/"+purpose+"organize/"+conn+"/0", 32)
		check(err)
		return key
	}
	key := derive("")
	share := wire.MCPSnapshot{All: true, Created: time.Now().UnixMilli(), Base: base64.StdEncoding.EncodeToString(o.Checkpoint.Signature), Documents: []wire.MCPDocument{}}
	box, err := share.Seal(o.Vault, conn, key)
	check(err)
	mac := hmac.New(sha256.New, derive("auto/"))
	mac.Write(box)
	proof := hex.EncodeToString(mac.Sum(nil))
	encode := func(v any) string { data, err := json.Marshal(v); check(err); return string(data) }
	seed, err := hkdf.Key(sha256.New, o.Key, []byte(o.Vault), "rmcsv/v2/mcp-recipient", 32)
	check(err)
	priv, err := ecdh.X25519().NewPrivateKey(seed)
	check(err)
	approval := map[string]any{"request": id, "vault": o.Vault, "recipient": hex.EncodeToString(priv.PublicKey().Bytes()), "mode": "organize", "connection": conn, "expires": 0, "capability": hex.EncodeToString(key), "snapshot": box, "autoProof": proof, "all": true}
	var reply struct{ Redirect string }
	check(json.Unmarshal(request("POST", "/mcp/approve", o.ReadToken, encode(approval), 200).Body.Bytes(), &reply))
	cb, err := url.Parse(reply.Redirect)
	check(err)
	form := url.Values{"client_id": {client}, "resource": {origin + "/mcp"}, "grant_type": {"authorization_code"}, "code": {cb.Query().Get("code")}, "code_verifier": {verifier}, "redirect_uri": {callback}}
	var tokens struct {
		Access string `json:"access_token"`
	}
	check(json.Unmarshal(request("POST", "/mcp/token", "", form.Encode(), 200).Body.Bytes(), &tokens))
	call := func(name string, args any) string {
		t.Helper()
		body := encode(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
		result := request("POST", "/mcp", tokens.Access, body, 200).Body.String()
		if strings.Contains(result, `"isError":true`) || strings.Contains(result, `"error":`) {
			t.Fatalf("tool %s failed: %.250s", name, result)
		}
		return result
	}
	if !strings.Contains(call("get_sync_status", struct{}{}), `"preparing_documents":true`) {
		t.Fatal("expected initial preparation")
	}
	check(backend.refreshMCP(ctx))
	check(backend.refreshMCP(ctx)) // same head, no update
	if r := call("search_library", struct{}{}); !strings.Contains(r, `"all_pages":true`) || !strings.Contains(r, `"page_count":90`) {
		t.Fatal("all pages missing")
	}
	if os.Getenv("RMCSV_MCP_RENDERER_DIR") != "" {
		page := call("read_pages", map[string]any{"id": book, "pages": []int{90}})
		if !strings.Contains(page, "image/jpeg") {
			t.Fatal("no rendered page")
		}
	}
	call("set_favorite", map[string]any{"id": book, "favorite": true})
	_, err = backend.Head(ctx)
	check(err)
	select {
	case <-backend.shareWake:
	default:
		t.Fatal("native commit didn't wake share worker")
	}
	check(backend.refreshMCP(ctx))
	if !strings.Contains(call("search_library", struct{}{}), `"favorite":true`) {
		t.Fatal("shared changes missing")
	}
	dest := filepath.Join(t.TempDir(), "restored")
	_, err = library.Restore(ctx, &o.Access, dest)
	check(err)
	content, err := os.ReadFile(filepath.Join(dest, book+".content"))
	check(err)
	if !bytes.Equal(content, []byte(`{"pageCount":90,"fileType":"notebook"}`)) {
		t.Fatal("backup changed")
	}
	manage := "/mcp/connection?vault=" + o.Vault
	// Saving the same all-document permission must never replace a ready
	// tablet copy with the browser's metadata-only bootstrap snapshot.
	request("PUT", manage, o.ReadToken, encode(map[string]any{"connection": conn, "autoProof": proof, "snapshot": box, "all": true}), 204)
	if !strings.Contains(call("search_library", struct{}{}), `"all_pages":true`) {
		t.Fatal("refresh made previously shared files unavailable")
	}
	check(backend.refreshMCP(ctx))
	// Return to catalog only. This is a real consent change so it retires
	// the old share immediately, even with the tablet asleep.
	share.All = false
	catalog, err := share.Seal(o.Vault, conn, key)
	check(err)
	request("PUT", manage, o.ReadToken, encode(map[string]any{"connection": conn, "snapshot": catalog}), 204)
	if strings.Contains(call("search_library", struct{}{}), `"all_pages":true`) {
		t.Fatal("selection change retained the previous files")
	}
	// The relay can read a shared copy with the access token but cannot
	// manufacture an authenticated automatic refresh from that permission.
	request("PUT", manage, o.ReadToken, encode(map[string]any{"connection": conn, "autoProof": strings.Repeat("0", 64), "snapshot": box, "all": true}), 204)
	if backend.refreshMCP(context.Background()) == nil {
		t.Fatal("accepted invalid proof")
	}
	request("DELETE", manage, o.ReadToken, "", 204)
	check(backend.refreshMCP(ctx))
	request("POST", "/mcp", tokens.Access, "{}", 401)
}
