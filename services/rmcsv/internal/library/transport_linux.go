package library

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// The tablet's sync worker gives up after 30 seconds. A connection that lost
// its Wi-Fi route during sleep can otherwise retransmit for several minutes.
const relayAckTimeout = 8 * time.Second

func newRelayTransport() http.RoundTripper {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	dialer := &net.Dialer{
		Timeout:   4 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   setRelayAckTimeout,
	}
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		// DHCP, DNS and routes can become available at different points after wake.
		// Only retry the dial here: even a write is safe before a connection exists.
		ctx, cancel := context.WithTimeout(ctx, 18*time.Second)
		defer cancel()
		for delay := 250 * time.Millisecond; ; delay = min(delay*2, 2*time.Second) {
			conn, err := dialer.DialContext(ctx, network, addr)
			if err == nil || ctx.Err() != nil || !retryableDial(err) {
				return conn, err
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
			}
		}
	}
	return linuxRelayTransport{transport}
}

func retryableDial(err error) bool {
	var dns *net.DNSError
	var timeout net.Error
	return errors.As(err, &dns) || (errors.As(err, &timeout) && timeout.Timeout()) ||
		errors.Is(err, unix.ENETUNREACH) || errors.Is(err, unix.EHOSTUNREACH) ||
		errors.Is(err, unix.ENETDOWN) || errors.Is(err, unix.EADDRNOTAVAIL) || errors.Is(err, unix.ECONNREFUSED)
}

func setRelayAckTimeout(_, _ string, conn syscall.RawConn) error {
	var sockErr error
	if err := conn.Control(func(fd uintptr) {
		sockErr = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_USER_TIMEOUT, int(relayAckTimeout.Milliseconds()))
	}); err != nil {
		return err
	}
	return sockErr
}

type linuxRelayTransport struct{ *http.Transport }

func (t linuxRelayTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := t.Transport.RoundTrip(req)
	if err == nil || req.Method != http.MethodGet || (req.Body != nil && req.Body != http.NoBody) || req.Context().Err() != nil {
		return res, err
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return nil, err // The dial already waited for connectivity.
	}
	if errors.Is(err, unix.ETIMEDOUT) || errors.Is(err, unix.ECONNRESET) || errors.Is(err, unix.EPIPE) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return t.Transport.RoundTrip(req)
	}
	return nil, err
}
