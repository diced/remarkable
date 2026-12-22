package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// Vite changes these public asset URLs whenever their contents change.
var versionedAsset = regexp.MustCompile(`^assets/[^/]+-[A-Za-z0-9_-]{8}\.(js|mjs|css|woff2)$`)

func newSiteHandler(api http.Handler, root, target string) (http.Handler, error) {
	connect := "'self'"
	if target == "" {
		target = "."
	} else {
		u, err := url.Parse(target)
		if err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(target, `?#\`) ||
			strings.ContainsAny(u.Host, `*;'",%`) ||
			(u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()))) {
			return nil, errors.New("RMCSV_PUBLIC_RELAY must be an HTTPS URL or a loopback HTTP URL")
		}
		connect += " " + u.Scheme + "://" + u.Host
	}
	// The configured relay is public, but the origin serving this JavaScript is trusted with user input.
	config, err := json.Marshal(map[string]string{"relay": target})
	if err != nil {
		return nil, err
	}
	policy := "default-src 'none'; base-uri 'none'; script-src 'self' 'wasm-unsafe-eval'; worker-src 'self'; style-src 'self'; connect-src " + connect +
		"; img-src 'self' data: blob:; font-src 'self' blob: data:; frame-ancestors 'none'; form-action 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2" || strings.HasPrefix(r.URL.Path, "/v2/") {
			api.ServeHTTP(w, r)
			return
		}
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), publickey-credentials-get=(self), publickey-credentials-create=(self)")
		h.Set("Content-Security-Policy", policy)
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.Set("Allow", "GET, HEAD")
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		if r.URL.EscapedPath() != r.URL.Path {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/config.json" {
			h.Set("Content-Type", "application/json")
			h.Set("Content-Length", strconv.Itoa(len(config)))
			if r.Method == http.MethodGet {
				_, _ = w.Write(config)
			}
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		if r.URL.Path == "/" {
			name = "index.html"
		}
		contentType := readerAssetType(name)
		if contentType == "" {
			http.NotFound(w, r)
			return
		}
		f, err := os.OpenInRoot(root, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		h.Set("Content-Type", contentType)
		if versionedAsset.MatchString(name) {
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
			if serveCompressedAsset(w, r, root, name, info) {
				return
			}
		}
		http.ServeContent(w, r, name, info.ModTime(), f)
	}), nil
}

// Vite writes a Brotli variant of larger fingerprinted scripts and styles.
// Older builds, byte ranges and uncompressed clients use the original file.
func serveCompressedAsset(w http.ResponseWriter, r *http.Request, root, name string, plain fs.FileInfo) bool {
	if plain.Size() < 4096 || path.Ext(name) == ".woff2" {
		return false
	}
	h := w.Header()
	h.Add("Vary", "Accept-Encoding")
	// Let ServeContent handle failed write preconditions on its own. A
	// 412 must not inherit a compressed asset's length and encoding.
	if r.Header.Get("Range") != "" || r.Header.Get("If-Match") != "" ||
		r.Header.Get("If-Unmodified-Since") != "" || !acceptsBrotli(r.Header) {
		return false
	}
	f, err := os.OpenInRoot(root, name+".br")
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.ModTime().Before(plain.ModTime()) ||
		info.Size() <= 0 || info.Size() >= plain.Size() {
		return false
	}
	h.Set("Content-Encoding", "br")
	h.Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	http.ServeContent(w, r, name, info.ModTime(), f)
	return true
}

// Select Brotli only when explicitly requested at full preference.
func acceptsBrotli(h http.Header) bool {
	for _, line := range h.Values("Accept-Encoding") {
		for value := range strings.SplitSeq(line, ",") {
			coding, weight, explicit := strings.Cut(value, ";")
			if !strings.EqualFold(strings.TrimSpace(coding), "br") {
				continue
			}
			if !explicit {
				return true
			}
			key, q, _ := strings.Cut(weight, "=")
			quality, err := strconv.ParseFloat(strings.TrimSpace(q), 64)
			return strings.EqualFold(strings.TrimSpace(key), "q") && err == nil && quality == 1
		}
	}
	return false
}

func readerAssetType(name string) string {
	switch name {
	case "index.html":
		return "text/html; charset=utf-8"
	case "icons.svg":
		return "image/svg+xml"
	}
	if rest, ok := strings.CutPrefix(name, "pdfjs/"); ok && fs.ValidPath(rest) {
		dir, file, found := strings.Cut(rest, "/")
		if !found || strings.ContainsAny(file, `/\`) || strings.HasPrefix(file, ".") {
			return ""
		}
		switch dir {
		case "cmaps", "standard_fonts", "wasm", "iccs":
			switch path.Ext(file) {
			case ".bcmap", ".pfb", ".icc":
				return "application/octet-stream"
			case ".ttf":
				return "font/ttf"
			case ".wasm":
				return "application/wasm"
			case ".js":
				return "text/javascript; charset=utf-8"
			}
		}
		return ""
	}
	file, ok := strings.CutPrefix(name, "assets/")
	if !ok || !fs.ValidPath(file) || strings.ContainsAny(file, `/\`) || strings.HasPrefix(file, ".") {
		return ""
	}
	switch path.Ext(file) {
	case ".css":
		return "text/css; charset=utf-8"
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".woff2":
		return "font/woff2"
	}
	return ""
}
