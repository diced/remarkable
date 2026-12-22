package main

import (
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestReaderAssetEncoding(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "assets"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const script = "assets/doc-A1_bC-de.mjs"
	original := strings.Repeat("x", 5000)
	// Brotli encoding of the same 5,000 bytes, generated with node:zlib.
	br, err := hex.DecodeString("1b8713f825f0e2b14020680100")
	if err != nil {
		t.Fatal(err)
	}
	encoded := string(br)
	write(script, original)
	handler, err := newSiteHandler(http.NotFoundHandler(), root, "")
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, name string, headers http.Header, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/"+name, nil)
		r.Header = headers
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("request %s %s = %d", method, name, w.Code)
		}
		return w
	}
	prefer := http.Header{"Accept-Encoding": {"gzip, br"}}
	if w := request("GET", script, prefer, 200); w.Body.String() != original || w.Header().Get("Content-Encoding") != "" {
		t.Fatal("older build failed")
	}
	write(script+".br", encoded)
	for _, tc := range []struct {
		accept []string
		want   string
	}{
		{nil, original},
		{[]string{"br"}, encoded},
		{[]string{"gzip", "deflate, BR, zstd"}, encoded},
		{[]string{"br; q=1.000"}, encoded},
		{[]string{"br;q=0, *"}, original},
		{[]string{"br;q=0.2, identity"}, original},
		{[]string{"notbr, brx"}, original},
		{[]string{"br;q=no"}, original},
	} {
		w := request("GET", script, http.Header{"Accept-Encoding": tc.accept}, 200)
		h := w.Header()
		if w.Body.String() != tc.want || (h.Get("Content-Encoding") == "br") != (tc.want == encoded) ||
			h.Get("Content-Length") != strconv.Itoa(len(tc.want)) || h.Get("Vary") != "Accept-Encoding" ||
			h.Get("Content-Type") != "text/javascript; charset=utf-8" || !strings.Contains(h.Get("Cache-Control"), "immutable") {
			t.Fatalf("accept %v got %d body bytes and %v", tc.accept, w.Body.Len(), h)
		}
	}
	head := request("HEAD", script, prefer, 200)
	if head.Body.Len() != 0 || head.Header().Get("Content-Length") != strconv.Itoa(len(encoded)) || head.Header().Get("Content-Encoding") != "br" {
		t.Fatal("HEAD representation mismatch")
	}
	check := prefer.Clone()
	check.Set("If-Modified-Since", head.Header().Get("Last-Modified"))
	cached := request("GET", script, check, 304)
	if cached.Body.Len() != 0 || cached.Header().Get("Vary") != "Accept-Encoding" {
		t.Fatal("conditional request mismatch")
	}
	partial := prefer.Clone()
	partial.Set("Range", "bytes=4-8")
	w := request("GET", script, partial, 206)
	if w.Body.String() != "xxxxx" || w.Header().Get("Content-Encoding") != "" {
		t.Fatal("range was compressed")
	}
	for key, value := range map[string]string{
		"If-Match": `"obsolete"`, "If-Unmodified-Since": time.Unix(0, 0).UTC().Format(http.TimeFormat),
	} {
		stale := prefer.Clone()
		stale.Set(key, value)
		w := request("GET", script, stale, 412)
		if w.Body.Len() != 0 || w.Header().Get("Content-Length") != "" || w.Header().Get("Content-Encoding") != "" {
			t.Fatalf("%s left a stale payload header: %v", key, w.Header())
		}
	}
	request("GET", script+".br", prefer, 404)
	write("index.html", original)
	write("index.html.br", encoded)
	if w := request("GET", "", prefer, 200); w.Body.String() != original || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("unversioned page served as a cached asset")
	}
	stale := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(root, script+".br"), stale, stale); err != nil {
		t.Fatal(err)
	}
	if w := request("GET", script, prefer, 200); w.Body.String() != original {
		t.Fatal("stale variant served")
	}
}
