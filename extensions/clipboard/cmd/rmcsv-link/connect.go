package main

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"time"

	"rmcsv/clipboard/internal/transport"
)

var tailIPv4 = netip.MustParsePrefix("100.64.0.0/10")

// Resolve once, filter the actual addresses, then dial numerically. A change in
// the DNS answer cannot redirect a validated private address to a public one.
func connect(host string, port int, cert tls.Certificate, pin string) (*tls.Conn, error) {
	const deadline = 10 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()
	var candidates []netip.Addr
	if literal, err := netip.ParseAddr(host); err == nil {
		candidates = []netip.Addr{literal}
	} else {
		var err error
		candidates, err = net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
	}
	config := &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS13, MaxVersion: tls.VersionTLS13,
		NextProtos: []string{transport.ALPN},
		// Tablet certificates are self-signed. Sync and revocation check the
		// enrolled full pin here before TLS releases any application bytes.
		// New enrollment instead authenticates this session on both screens.
		InsecureSkipVerify: true,
		VerifyConnection: func(state tls.ConnectionState) error {
			peerPin, err := transport.PeerPin(state)
			if err != nil {
				return err
			}
			if pin != "" && peerPin != pin {
				return errors.New("tablet certificate mismatch")
			}
			return nil
		},
	}
	for _, address := range candidates {
		address = address.Unmap()
		if !(address.IsPrivate() || address.IsLinkLocalUnicast() || address.IsLoopback() || tailIPv4.Contains(address)) {
			continue
		}
		// An unreachable address from a multihomed tablet must leave time
		// for the resolver's other candidates.
		attempt, done := context.WithTimeout(ctx, 4*time.Second)
		dialer := &net.Dialer{KeepAliveConfig: transport.KeepAlive()}
		raw, err := dialer.DialContext(attempt, "tcp", net.JoinHostPort(address.String(), strconv.Itoa(port)))
		if err == nil {
			conn := tls.Client(raw, config)
			err = conn.HandshakeContext(attempt)
			if err == nil {
				done()
				return conn, nil
			}
			raw.Close()
		}
		done()
		if ctx.Err() != nil {
			break
		}
	}
	return nil, errors.New("no reachable local or Tailscale clipboard service")
}
