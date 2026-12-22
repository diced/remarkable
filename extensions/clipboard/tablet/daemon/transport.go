package main

import (
	"bufio"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"time"

	"rmcsv/clipboard/internal/transport"
)

func serverTLS(cert tls.Certificate, h *hub) *tls.Config {
	return &tls.Config{
		Certificates: []tls.Certificate{cert}, ClientAuth: tls.RequireAnyClientCert,
		MinVersion: tls.VersionTLS13, NextProtos: []string{transport.ALPN}, SessionTicketsDisabled: true,
		VerifyConnection: func(state tls.ConnectionState) error {
			pin, err := transport.PeerPin(state)
			if err != nil {
				return err
			}
			if !h.admission(pin) {
				return errors.New("unpaired")
			}
			return nil
		},
	}
}

type prefacedStream struct {
	net.Conn
	in  *bufio.Reader
	raw io.Closer
}

func (s prefacedStream) Read(b []byte) (int, error) { return s.in.Read(b) }
func (s prefacedStream) Close() error               { return s.raw.Close() }

func enroll(conn *tls.Conn, in *bufio.Reader, pin string, h *hub, window *enrollment) {
	state := conn.ConnectionState()
	code, err := transport.ComparisonCode(state)
	if err != nil {
		return
	}
	w := h.claimEnrollment(window, pin, code)
	if w == nil {
		return
	}
	defer func() {
		h.Lock()
		defer h.Unlock()
		h.endEnrollmentLocked(w)
	}()
	conn.SetDeadline(time.Unix(w.expires, 0))
	if transport.WriteControl(conn, "verify") != nil {
		return
	}
	go func() {
		if op, err := transport.ReadControl(in); err == nil && op == "confirm" {
			h.Lock()
			w.desktopOK = true
			h.confirmEnrollmentLocked(w)
			h.Unlock()
			// Detect a desktop cancellation while the tablet dialog is open.
			_, _ = in.ReadByte()
		}
		h.Lock()
		defer h.Unlock()
		h.endEnrollmentLocked(w)
	}()
	<-w.done
	if w.paired {
		conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_ = transport.WriteControl(conn, "paired")
	}
}

func serveTLS(raw net.Conn, config *tls.Config, h *hub) {
	defer raw.Close()
	window, accepting := h.connectionWindow()
	if !accepting || !allowedRoute(raw.LocalAddr(), raw.RemoteAddr()) {
		return
	}
	raw.SetDeadline(time.Now().Add(10 * time.Second))
	conn := tls.Server(raw, config)
	if conn.Handshake() != nil {
		return
	}
	state := conn.ConnectionState()
	pin := transport.Pin(state.PeerCertificates[0].Raw)
	in := bufio.NewReaderSize(conn, 1024)
	op, err := transport.ReadControl(in)
	if err != nil {
		return
	}
	switch op {
	case "pair":
		enroll(conn, in, pin, h, window)
	case "sync":
		raw.SetDeadline(time.Time{})
		// Reuse the reader after the preface, including any already buffered
		// bytes. Close the raw socket to immediately interrupt a blocked writer.
		stream(prefacedStream{conn, in, raw}, h, mac, pin)
	case "unpair":
		if h.revokeRemote(pin) {
			_ = transport.WriteControl(conn, "unpaired")
		}
	}
}
