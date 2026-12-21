// Command rmcsv serves the encrypted storage API and its browser reader.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"rmcsv/internal/relay"
)

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func run(ctx context.Context) error {
	if len(os.Args) > 2 || (len(os.Args) == 2 && os.Args[1] != "serve") {
		return errors.New("usage: rmcsv [serve]")
	}
	addr := env("RMCSV_LISTEN", "127.0.0.1:8081")
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return errors.New("invalid RMCSV_LISTEN")
	}
	cert, key := os.Getenv("RMCSV_TLS_CERT"), os.Getenv("RMCSV_TLS_KEY")
	if (cert == "") != (key == "") {
		return errors.New("set both RMCSV_TLS_CERT and RMCSV_TLS_KEY")
	}
	if cert == "" && !net.ParseIP(host).IsLoopback() && host != "localhost" && os.Getenv("RMCSV_BEHIND_PROXY") != "true" {
		return errors.New("configure TLS for non-loopback listeners, or set RMCSV_BEHIND_PROXY=true behind a trusted TLS proxy")
	}
	token, err := relay.ProvisionToken(env("RMCSV_PROVISION_FILE", "/run/secrets/rmcsv_provision"))
	if err != nil {
		return err
	}
	st, err := relay.Open(env("RMCSV_DATA", "/data"), token)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.SetScreenICE(os.Getenv("ICE_SERVERS")); err != nil {
		return err
	}
	api, err := st.ReaderHandler(os.Getenv("RMCSV_READER_ORIGIN"))
	if err != nil {
		return err
	}
	handler, err := newSiteHandler(api, env("RMCSV_SITE_DIR", "/www"), os.Getenv("RMCSV_PUBLIC_RELAY"))
	if err != nil {
		return err
	}
	handler, err = st.WithMCP(os.Getenv("RMCSV_MCP_ORIGIN"), handler)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer ln.Close()
	server := &http.Server{
		Handler: handler,
		// Release active sync watches and screen streams before the shutdown
		// deadline. Ordinary uploads can still finish their atomic writes.
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       10 * time.Minute,
		WriteTimeout:      10 * time.Minute,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    16 << 10,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS13},
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	exited := make(chan error, 1)
	go func() {
		if cert != "" {
			exited <- server.ServeTLS(ln, cert, key)
			return
		}
		exited <- server.Serve(ln)
	}()
	select {
	case err := <-exited:
		return err
	case <-ctx.Done():
		timeout, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return server.Shutdown(timeout)
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
