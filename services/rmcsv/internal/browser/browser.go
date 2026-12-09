// Package browser serves the independently installed reader UI on one ephemeral loopback origin.
package browser

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"rmcsv/internal/library"
	"rmcsv/internal/vault"
)

//go:embed index.html app.js style.css
var assets embed.FS

type app struct {
	access             *vault.Access
	save               func(*vault.Head) error
	scratch            string
	host               string
	mu                 sync.Mutex
	challenge, session string
	catalogHead        string
	catalog            []library.Document
	failed             bool
}

func randomToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return hex.EncodeToString(b)
}
func equal(a, b string) bool {
	return len(a) == 64 && len(b) == 64 && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func (s *app) lock() error {
	// Invalidate an in-memory session before another unlock can be attempted.
	s.session = ""
	s.catalogHead = ""
	s.catalog = nil
	s.challenge = ""
	token := randomToken()
	f, err := os.OpenFile(s.unlockPath(), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = io.WriteString(f, token+"\n")
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	s.challenge = token
	return nil
}

func (s *app) unlockPath() string { return filepath.Join(s.scratch, "reader-unlock.key") }

// Serve runs until ctx is canceled. The terminal receives an ordinary URL and the
// private unlock file's path. The actual challenge is never placed in a URL or log.
func Serve(ctx context.Context, a *vault.Access, save func(*vault.Head) error, link io.Writer) error {
	if err := a.Validate(); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "rmcsv-reader-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()
	s := &app{access: a, save: save, scratch: dir, host: ln.Addr().String()}
	if err = s.lock(); err != nil {
		return err
	}
	if _, err = fmt.Fprintf(link, "Open http://%s/\nChoose this private unlock file in the reader:\n%s\nPress Ctrl+C to close the reader.\n", s.host, s.unlockPath()); err != nil {
		return err
	}
	server := &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192, ErrorLog: log.New(io.Discard, "", 0), BaseContext: func(net.Listener) context.Context { return ctx }}
	done := make(chan error, 1)
	go func() { done <- server.Serve(ln) }()
	select {
	case err = <-done:
		return err
	case <-ctx.Done():
		shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err = server.Shutdown(shut); err != nil {
			server.Close()
		}
		return nil
	}
}

func (s *app) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; form-action 'none'; base-uri 'none'; frame-ancestors 'none'")
	const denied = "Request denied"
	if r.Host != s.host || r.URL.RawQuery != "" || r.URL.ForceQuery || r.URL.IsAbs() {
		http.Error(w, denied, 403)
		return
	}
	origins := r.Header.Values("Origin")
	if len(origins) > 1 || len(origins) == 1 && origins[0] != "http://"+s.host {
		http.Error(w, denied, 403)
		return
	}
	if r.Method == http.MethodGet {
		var name, kind string
		switch r.URL.Path {
		case "/":
			name, kind = "index.html", "text/html; charset=utf-8"
		case "/app.js":
			name, kind = "app.js", "text/javascript; charset=utf-8"
		case "/style.css":
			name, kind = "style.css", "text/css; charset=utf-8"
		default:
			http.NotFound(w, r)
			return
		}
		body, err := assets.ReadFile(name)
		if err != nil {
			http.Error(w, "Reader asset unavailable", 500)
			return
		}
		w.Header().Set("Content-Type", kind)
		w.Write(body)
		return
	}
	if r.Method != http.MethodPost || len(origins) != 1 || r.Header.Get("Content-Type") != "application/json" ||
		(r.Header.Get("Sec-Fetch-Site") != "" && r.Header.Get("Sec-Fetch-Site") != "same-origin") {
		http.Error(w, denied, 403)
		return
	}
	var input struct {
		Code string `json:"code"`
		ID   string `json:"id"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || decoder.Decode(&struct{}{}) != io.EOF {
		http.Error(w, "Invalid request", 400)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed {
		http.Error(w, "Restart the reader to reload its trusted checkpoint", 503)
		return
	}
	if r.URL.Path == "/api/unlock" {
		if !equal(s.challenge, input.Code) {
			http.Error(w, "Unlock file is invalid or already used", 401)
			return
		}
		if err := os.Remove(s.unlockPath()); err != nil {
			http.Error(w, "Cannot retire unlock file", 500)
			return
		}
		s.challenge = ""
		s.session = randomToken()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"session": s.session})
		return
	}
	auth := r.Header.Values("Authorization")
	if len(auth) != 1 || !strings.HasPrefix(auth[0], "Bearer ") || !equal(s.session, strings.TrimPrefix(auth[0], "Bearer ")) {
		http.Error(w, "Reader locked", 401)
		return
	}
	switch r.URL.Path {
	case "/api/lock":
		if err := s.lock(); err != nil {
			http.Error(w, "Restart the reader to unlock again", 500)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case "/api/catalog":
		docs, h, err := library.CatalogSince(r.Context(), s.access, s.catalogHead)
		if err != nil {
			http.Error(w, "Could not authenticate or retrieve the library", 502)
			return
		}
		if !s.checkpoint(w, h) {
			return
		}
		if docs != nil {
			s.catalogHead = h.ID()
			s.catalog = docs
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(s.catalog)
	case "/api/export", "/api/pdf":
		s.download(w, r, input.ID)
	default:
		http.NotFound(w, r)
	}
}

func (s *app) checkpoint(w http.ResponseWriter, h *vault.Head) bool {
	if err := s.save(h); err != nil {
		s.failed = true
		http.Error(w, "Could not save the verified checkpoint; restart the reader", 500)
		return false
	}
	return true
}

func (s *app) download(w http.ResponseWriter, r *http.Request, id string) {
	f, err := temporaryDownload(s.scratch)
	if err != nil {
		http.Error(w, "Cannot stage a local export", 500)
		return
	}
	defer f.Close()
	name := "notebook.rmdoc"
	var h *vault.Head
	if r.URL.Path == "/api/pdf" {
		name = "original.pdf"
		h, err = library.OriginalPDF(r.Context(), s.access, id, f)
	} else {
		h, err = library.WriteDocument(r.Context(), s.access, id, f)
	}
	if err != nil {
		http.Error(w, "Could not verify or export this document", 502)
		return
	}
	if !s.checkpoint(w, h) {
		return
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		http.Error(w, "Local export unavailable", 500)
		return
	}
	// Original PDFs are downloads. Untrusted document formats never run in this origin.
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	if info, err := f.Stat(); err == nil {
		w.Header().Set("Content-Length", fmt.Sprint(info.Size()))
	}
	io.Copy(w, f)
}
