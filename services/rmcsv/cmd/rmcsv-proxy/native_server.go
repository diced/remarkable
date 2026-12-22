package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"rmcsv/internal/endpoint"
	"rmcsv/internal/library"
	"rmcsv/internal/nativescreen"
	"rmcsv/internal/nativesync"
	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

const defaultNativeSource = "/home/root/.local/share/remarkable/xochitl"
const oldProxyDir = "/home/root/rmfakecloud"

//go:embed native_activate.sh
var nativeSwitchScript string

type nativeOptions struct {
	stateDir, source, listen, host, cert, key, config string
	fromPreviousRoute                                 bool
}

func runNativeCommand(ctx context.Context, name string, args []string) (bool, error) {
	switch name {
	case "activate", "deactivate":
		if len(args) != 0 {
			return true, errors.New("the standard proxy switch takes no options; use serve for custom installations")
		}
		binary, err := os.Executable()
		if err != nil {
			return true, err
		}
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", nativeSwitchScript, "rmcsv-switch", name, binary)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		return true, cmd.Run()
	case "check-native":
		if len(args) != 0 {
			return true, errors.New("unexpected arguments")
		}
		return true, checkNativeListener(ctx)
	case "serve", "prepare-native", "native-code":
	default:
		return false, nil
	}
	var o nativeOptions
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.StringVar(&o.stateDir, "state-dir", "", "private tablet identity directory")
	if name == "prepare-native" {
		flags.BoolVar(&o.fromPreviousRoute, "from-previous-route", false, "compare the previous cloud checkpoint before switching back to rmcsv")
	}
	if name != "native-code" {
		flags.StringVar(&o.source, "source", defaultNativeSource, "native library used to establish the first sync root")
		flags.StringVar(&o.host, "native-host", "local.appspot.com", "authority returned by local native discovery")
		flags.StringVar(&o.config, "native-config", "/home/root/.config/remarkable/xochitl.conf", "tablet's existing paired account settings")
		flags.StringVar(&o.cert, "tls-cert", oldProxyDir+"/proxy.bundle.crt", "trusted native listener certificate chain")
		flags.StringVar(&o.key, "tls-key", oldProxyDir+"/proxy.key", "native listener TLS private key")
		flags.StringVar(&o.listen, "listen", "127.0.0.1:443", "TLS loopback listener address")
	}
	if err := flags.Parse(args); err != nil {
		return true, err
	}
	if flags.NArg() != 0 {
		return true, errors.New("unexpected positional arguments")
	}
	state, err := endpoint.StateFile(o.stateDir, "proxy")
	if err != nil {
		return true, err
	}
	var owner vault.Owner
	if err := vault.Load(state, &owner); err != nil {
		return true, err
	}
	if owner.Checkpoint == nil {
		return true, errBaseline
	}
	if name == "native-code" {
		code, err := nativesync.CreatePairCode(filepath.Dir(state))
		if err == nil {
			fmt.Println("Pairing code for Settings → Account:", code)
		}
		return true, err
	}
	ctx, cancel := signal.NotifyContext(ctx, syscall.SIGTERM)
	defer cancel()
	return true, runNativeServer(ctx, state, &owner, o, name == "prepare-native")
}

func runNativeServer(ctx context.Context, state string, owner *vault.Owner, o nativeOptions, prepare bool) error {
	host, _, err := net.SplitHostPort(o.listen)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return errors.New("native sync requires a numeric loopback listener")
	}
	authority, err := url.Parse("https://" + o.host)
	if err != nil || authority.Host != o.host || authority.Hostname() == "" || authority.User != nil {
		return errors.New("invalid local discovery authority")
	}
	cert, err := tls.LoadX509KeyPair(o.cert, o.key)
	if err != nil {
		return fmt.Errorf("native TLS certificate: %w", err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return err
	}
	if err := leaf.VerifyHostname(authority.Hostname()); err != nil {
		return fmt.Errorf("native TLS certificate does not cover the discovery hostname: %w", err)
	}
	source, err := filepath.EvalSymlinks(o.source)
	if err != nil {
		return err
	}
	source, err = filepath.Abs(source)
	if err != nil {
		return err
	}
	identity, err := filepath.EvalSymlinks(filepath.Dir(state))
	if err != nil {
		return err
	}
	if within(source, identity) || within(identity, source) {
		return errors.New("keep the source library and proxy identity in separate directories")
	}
	if err := checkCompetingPublisher(state); err != nil {
		return err
	}
	auth, err := nativesync.NewAuth(hex.EncodeToString(owner.SigningSeed), owner.Vault, o.host, o.config, filepath.Dir(state))
	if err != nil {
		return err
	}
	backend, err := openNativeBackend(state, o.source)
	if err != nil {
		return err
	}
	// An existing remote head may be older than My files. Always refresh the
	// verified tablet baseline before offering the first native root.
	marker := filepath.Join(filepath.Dir(state), "native-enabled")
	var pin string
	err = vault.Load(marker, &pin)
	if prepare || errors.Is(err, os.ErrNotExist) {
		// Older backup-only relays support signed heads but cannot deliver web
		// changes. Verify the new API before switching a working native route.
		if _, e := library.WaitForNativeChanges(ctx, owner, strings.Repeat("0", 64)); e != nil {
			return fmt.Errorf("native change feed unavailable; verify the relay URL and update the rmcsv server before activation: %w", safeSyncError(e))
		}
	}
	switch {
	case errors.Is(err, os.ErrNotExist):
		// A crash can leave a verified root just before the cutover marker.
		// In that case a filesystem backup must not supersede the native journal.
		if _, e := os.Stat(filepath.Join(backend.dir, "root.json")); errors.Is(e, os.ErrNotExist) {
			if _, err := syncPass(ctx, state, o.source, &watchState{}); err != nil {
				return fmt.Errorf("native baseline: %w", safeSyncError(err))
			}
		} else if e != nil {
			return e
		}
		if err = backend.Enable(ctx, o.fromPreviousRoute); err != nil {
			return fmt.Errorf("prepare native sync: %w", safeSyncError(err))
		}
	case err != nil:
		return err
	case pin != owner.Vault:
		return errors.New("native route belongs to a different vault")
	case prepare:
		if err = backend.Enable(ctx, o.fromPreviousRoute); err != nil {
			return safeSyncError(err)
		}
	}
	if prepare {
		fmt.Println("Verified native sync root and local TLS configuration.")
		return nil
	}
	service := nativesync.New(backend, auth.Authorized, auth.Account())
	screen := nativescreen.New(ctx, auth.ScreenIdentity, service.SendScreenMessage, library.ScreenPublisher{Owner: owner})
	defer screen.Close()
	service.HandleScreen(screen)
	listener, err := net.Listen("tcp", o.listen)
	if err != nil {
		return fmt.Errorf("native listener: %w", err)
	}
	defer listener.Close()
	handler := auth.Middleware(service)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/liveness" {
			w.Header().Set("X-Rmcsv-Native", "1")
		}
		handler.ServeHTTP(w, r)
	}), TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}},
		ReadHeaderTimeout: 10 * time.Second, WriteTimeout: 15 * time.Minute, ReadTimeout: 15 * time.Minute, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 32 << 10,
		ErrorLog: log.New(io.Discard, "", 0), BaseContext: func(net.Listener) context.Context { return ctx }}
	go func() { <-ctx.Done(); _ = srv.Close() }()
	backend.shareWake = make(chan struct{}, 1)
	backend.inkWake = make(chan struct{}, 1)
	go backend.watchMCP(ctx)
	go watchNativeQueue(ctx, owner, backend, service)
	fmt.Println("Serving native sync on", o.listen)
	err = srv.ServeTLS(listener, "", "")
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func watchNativeQueue(ctx context.Context, owner *vault.Owner, backend *nativeBackend, service *nativesync.Service) {
	var previous library.NativeQueue
	delay := time.Second
	for ctx.Err() == nil {
		next, err := pollNativeQueue(ctx, owner, previous.Cursor, service.Rechecks())
		if err == nil && next.Cursor == "" {
			previous = library.NativeQueue{}
			continue
		}
		if err == nil && next.Cursor != previous.Cursor {
			err = backend.dispatchNativeWake(ctx, previous, next, service.Notify)
		}
		if err != nil {
			// The first successful check after an outage must notify xochitl even
			// if the website queue has not changed since the last successful sync.
			previous = library.NativeQueue{}
			wait, wake := delay, service.Rechecks()
			if hold := time.Until(library.RelayRetryAt(err)); hold > 0 {
				// Reconnects may wake a network retry, but must respect a busy relay.
				wait, wake = max(wait, hold), nil
			}
			select {
			case <-ctx.Done():
				return
			case <-wake:
			case <-time.After(wait):
			}
			delay = min(2*delay, time.Minute)
			continue
		}
		previous = next
		delay = time.Second
	}
}

func (b *nativeBackend) dispatchNativeWake(ctx context.Context, previous, next library.NativeQueue, notify func()) error {
	// Only two consecutive empty queues for the same selection and
	// checkpoint can differ solely by the handwriting generation.
	if next.Selection != "" && next.Selection == previous.Selection && next.Head == previous.Head && b.nativeIdle(next.Head) {
		b.requestMCPInkRefresh()
		return nil
	}
	if _, err := b.Head(ctx); err != nil {
		return err
	}
	b.requestMCPRefresh()
	notify()
	return nil
}

// A watch hint is never sufficient on its own. Leave any outstanding
// transaction, epoch change or uncertain tablet state to the full Head path.
func (b *nativeBackend) nativeIdle(pin string) bool {
	b.roots.Lock()
	defer b.roots.Unlock()
	if b.rootBackoff != nil {
		return false
	}
	_, unlock, err := endpoint.StateLock(filepath.Dir(b.state), "proxy")
	if err != nil {
		return false
	}
	defer unlock()
	for _, name := range []string{b.state + ".pending", filepath.Join(b.dir, "commit.json")} {
		if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	var o vault.Owner
	var st nativeState
	if vault.Load(b.state, &o) != nil || o.Checkpoint == nil || o.Checkpoint.ID() != pin ||
		vault.Load(filepath.Join(b.dir, "root.json"), &st) != nil || st.Pin != pin || st.Epoch != o.Epoch ||
		st.Head.Generation < 1 || !wire.ValidID(st.Head.Hash) {
		return false
	}
	cached, exists, err := tabletCachedHead(b.source)
	return err == nil && (!exists || cached == st.Head)
}

// An empty cursor requests an immediate authenticated check. A socket reconnect
// interrupts the normal 50-second long poll so the tablet need not wait for it.
func pollNativeQueue(ctx context.Context, owner *vault.Owner, cursor string, recheck <-chan struct{}) (library.NativeQueue, error) {
	return pollQueue(ctx, cursor, recheck, func(ctx context.Context, cursor string) (library.NativeQueue, error) {
		return library.WaitForNativeQueue(ctx, owner, cursor)
	})
}

func pollQueue(ctx context.Context, cursor string, recheck <-chan struct{}, wait func(context.Context, string) (library.NativeQueue, error)) (library.NativeQueue, error) {
	if cursor == "" {
		// Coalesce reconnects into this check. The zero cursor always gets an
		// immediate response, so allow the same Wi-Fi budget as a head read.
		select {
		case <-recheck:
		default:
		}
		check, cancel := context.WithTimeout(ctx, 24*time.Second)
		defer cancel()
		return wait(check, strings.Repeat("0", 64))
	}
	poll, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	var next library.NativeQueue
	var err error
	go func() {
		next, err = wait(poll, cursor)
		close(done)
	}()
	select {
	case <-recheck:
		cancel()
		<-done
		// A busy response may have arrived concurrently with the reconnect.
		if !library.RelayRetryAt(err).IsZero() {
			return library.NativeQueue{}, err
		}
		return library.NativeQueue{}, nil
	case <-done:
		return next, err
	}
}

// Verify the tablet trusts the native endpoint before declaring activation successful.
func checkNativeListener(ctx context.Context) error {
	u := "https://local.appspot.com/liveness"
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, "127.0.0.1:443")
	}}
	client := &http.Client{Transport: transport, Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r, err := http.NewRequestWithContext(ctx, http.MethodHead, u, nil)
	if err != nil {
		return err
	}
	res, err := client.Do(r)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Header.Get("X-Rmcsv-Native") != "1" {
		return errors.New("native sync listener is not ready")
	}
	return nil
}
