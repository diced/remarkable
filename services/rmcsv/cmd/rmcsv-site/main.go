// Command rmcsv-site serves only the publicly distributed reader and its relay address.
// Deploy this process on a trusted reader origin independently from storage.
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"time"
)

func main() {
	root := os.Getenv("RMCSV_SITE_DIR")
	if root == "" {
		root = "/www"
	}
	target := os.Getenv("RMCSV_PUBLIC_RELAY")
	var connect string
	if target != "" {
		u, err := url.Parse(target)
		if err != nil || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" ||
			(u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback())) {
			log.Fatal("invalid RMCSV_PUBLIC_RELAY")
		}
		connect = u.Scheme + "://" + u.Host
	} else {
		connect = "https:"
	}
	files := http.FileServer(http.Dir(root))
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), publickey-credentials-get=(self), publickey-credentials-create=(self)")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; script-src 'self'; style-src 'self'; connect-src 'self' "+connect+"; img-src 'self' data: blob:; font-src 'self'; frame-ancestors 'none'; form-action 'none'")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.WriteHeader(405)
			return
		}
		if r.URL.Path == "/config.json" {
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodGet {
				json.NewEncoder(w).Encode(map[string]string{"relay": target})
			}
			return
		}
		switch path.Ext(r.URL.Path) {
		case ".html", ".css", ".js", ".txt", ".svg", ".woff2":
		case "":
			if r.URL.Path == "/" {
				break
			}
			fallthrough
		default:
			http.NotFound(w, r)
			return
		}
		files.ServeHTTP(w, r)
	})
	addr := os.Getenv("RMCSV_SITE_LISTEN")
	if addr == "" {
		addr = "127.0.0.1:8082"
	}
	server := http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
	if err := server.ListenAndServe(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
