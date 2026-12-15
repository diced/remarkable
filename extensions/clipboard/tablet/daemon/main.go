package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"rmcsv/clipboard/internal/transport"
)

func privateDir(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() || fi.Mode().Perm()&0077 != 0 {
		return errors.New("expected a private directory")
	}
	return nil
}

func atomicFile(dir, name string, b []byte, replace bool) error {
	f, err := os.CreateTemp(dir, ".tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	ce := f.Close()
	if err != nil {
		return err
	}
	if ce != nil {
		return ce
	}
	dest := filepath.Join(dir, name)
	if replace {
		return os.Rename(f.Name(), dest)
	}
	return os.Link(f.Name(), dest)
}

// A temporary accept failure must not leave a listening socket with no
// goroutine taking connections. Back off if the kernel remains busy.
func acceptConnections(listener net.Listener, dispatch func(net.Conn)) {
	var delay time.Duration
	for {
		c, err := listener.Accept()
		if err == nil {
			delay = 0
			dispatch(c)
			continue
		}
		if errors.Is(err, net.ErrClosed) {
			return
		}
		delay = min(time.Second, max(10*time.Millisecond, delay*2))
		time.Sleep(delay)
	}
}

func serve(dir, socket, addr string, discovery bool) error {
	if err := releaseInheritedFiles(); err != nil {
		return err
	}
	rundir := filepath.Dir(socket)
	if err := privateDir(rundir); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(rundir, "lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return errors.New("already running")
	}
	// The private directory and exclusive service lock protect the stale socket.
	if fi, e := os.Lstat(socket); e == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return errors.New("socket path occupied")
		}
		if err = os.Remove(socket); err != nil {
			return err
		}
	}
	local, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	defer local.Close()
	if err = os.Chmod(socket, 0600); err != nil {
		return err
	}
	// V1 SSH credentials and policy stay untouched for a reversible rollback.
	state := filepath.Join(dir, "v2")
	if err := privateDir(state); err != nil {
		return err
	}
	stateLock, err := os.Open(state)
	if err != nil {
		return err
	}
	defer stateLock.Close()
	if err = syscall.Flock(int(stateLock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("pairing state already in use")
	}
	cert, err := transport.Identity(state, true)
	if err != nil {
		return err
	}
	pin, err := loadPin(state)
	if err != nil {
		return err
	}
	h, err := newHub(state, pin)
	if err != nil {
		return err
	}
	listen := net.ListenConfig{KeepAliveConfig: transport.KeepAlive()}
	tcp, err := listen.Listen(context.Background(), "tcp", addr)
	if err != nil {
		return err
	}
	defer tcp.Close()
	config := serverTLS(cert, h)
	go acceptConnections(local, func(c net.Conn) {
		go stream(clipboardStream{c, transport.SyncWriter{Conn: c}, c}, h, tablet, "")
	})
	slots := make(chan struct{}, 8)
	go acceptConnections(tcp, func(c net.Conn) {
		select {
		case slots <- struct{}{}:
			go func() { defer func() { <-slots }(); serveTLS(c, config, h) }()
		default:
			c.Close()
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if discovery {
		go advertise(ctx, tcp.Addr().(*net.TCPAddr).Port, transport.Pin(cert.Certificate[0])[:12])
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sig)
	<-sig
	return nil
}

func run() error {
	dir := flag.String("state", "/home/root/.local/state/rmuc", "private pairing and settings directory")
	socket := flag.String("socket", "/run/rmuc/bridge.sock", "private GUI socket")
	addr := flag.String("listen", ":48723", "private-network TLS clipboard service address")
	mdns := flag.Bool("bonjour", true, "announce the clipboard service")
	flag.Parse()
	if flag.NArg() != 1 || flag.Arg(0) != "serve" {
		return errors.New("expected serve")
	}
	if err := privateDir(*dir); err != nil {
		return err
	}
	return serve(*dir, *socket, *addr, *mdns)
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "rmuc:", err)
		os.Exit(1)
	}
}
