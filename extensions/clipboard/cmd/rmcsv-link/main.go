// rmcsv-link is the bundled transport for the rmcsv desktop app. Its
// standard streams carry control messages during enrollment or raw clipboard
// frames during sync. Never print input, frames, or identity material.
package main

import (
	"bufio"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"rmcsv/clipboard/internal/transport"
)

func expect(reader *bufio.Reader, want string) error {
	op, err := transport.ReadControl(reader)
	if err != nil {
		return err
	}
	if op != want {
		return errors.New("unexpected control frame")
	}
	return nil
}

func pair(conn *tls.Conn, remote *bufio.Reader) error {
	const timeout = 2 * time.Minute
	conn.SetDeadline(time.Now().Add(timeout))
	if err := expect(remote, "verify"); err != nil {
		return err
	}
	state := conn.ConnectionState()
	pin := transport.Pin(state.PeerCertificates[0].Raw)
	code, err := transport.ComparisonCode(state)
	if err != nil {
		return err
	}
	out := json.NewEncoder(os.Stdout)
	if err := out.Encode(map[string]string{"op": "verify", "code": code, "pin": pin}); err != nil {
		return err
	}
	confirmed := make(chan error, 1)
	paired := make(chan error, 1)
	go func() { confirmed <- expect(bufio.NewReaderSize(os.Stdin, 1024), "confirm") }()
	go func() { paired <- expect(remote, "paired") }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-confirmed:
		if err != nil {
			return err
		}
	case <-paired:
		return errors.New("tablet closed enrollment before confirmation")
	case <-timer.C:
		return errors.New("pairing expired")
	}
	if err := transport.WriteControl(conn, "confirm"); err != nil {
		return err
	}
	if err := <-paired; err != nil {
		return err
	}
	return out.Encode(map[string]string{"op": "paired", "pin": pin})
}

func syncClipboard(conn *tls.Conn, remote *bufio.Reader) error {
	incoming := make(chan error, 1)
	outgoing := make(chan error, 1)
	go func() {
		_, err := io.Copy(os.Stdout, remote)
		incoming <- err
	}()
	go func() {
		_, err := io.Copy(transport.SyncWriter{Conn: conn}, os.Stdin)
		outgoing <- err
	}()
	select {
	case err := <-incoming:
		return err
	case err := <-outgoing:
		if err != nil {
			return err
		}
	}
	// On normal input EOF, permit pending responses to drain briefly.
	conn.SetDeadline(time.Now().Add(2 * time.Second))
	if err := conn.CloseWrite(); err != nil {
		return err
	}
	select {
	case err := <-incoming:
		return err
	case <-time.After(2 * time.Second):
		return nil
	}
}

type deviceProtector struct{}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("operation required")
	}
	op := args[0]
	if op != "pair" && op != "sync" && op != "unpair" && op != "protect" {
		return errors.New("unknown operation")
	}
	options := flag.NewFlagSet("rmcsv-link", flag.ContinueOnError)
	options.SetOutput(io.Discard)
	host := options.String("host", "", "tablet hostname or IP")
	port := options.Int("port", 48723, "tablet port")
	dir := options.String("state", "", "desktop identity directory")
	pin := options.String("pin", "", "full enrolled tablet certificate fingerprint")
	if err := options.Parse(args[1:]); err != nil || options.NArg() != 0 || *dir == "" {
		return errors.New("invalid arguments")
	}
	if op == "protect" {
		if options.NFlag() != 1 {
			return errors.New("protect only accepts a state directory")
		}
		_, err := transport.DesktopIdentity(*dir, false, deviceProtector{})
		var missing *os.PathError
		if errors.As(err, &missing) && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if *host == "" || *port < 1 || *port > 65535 {
		return errors.New("invalid tablet address")
	}
	if op == "pair" {
		if *pin != "" {
			return errors.New("enrollment takes no previous pin")
		}
	} else if !transport.ValidPin(*pin) {
		return errors.New("invalid tablet fingerprint")
	}
	cert, err := transport.DesktopIdentity(*dir, op == "pair", deviceProtector{})
	if err != nil {
		return err
	}
	conn, err := connect(*host, *port, cert, *pin)
	if err != nil {
		return err
	}
	defer conn.NetConn().Close()
	conn.SetDeadline(time.Now().Add(8 * time.Second))
	if err := transport.WriteControl(conn, op); err != nil {
		return err
	}
	remote := bufio.NewReaderSize(conn, 4096)
	switch op {
	case "pair":
		return pair(conn, remote)
	case "unpair":
		return expect(remote, "unpaired")
	default:
		conn.SetDeadline(time.Time{})
		return syncClipboard(conn, remote)
	}
}

func main() {
	if run(os.Args[1:]) != nil {
		fmt.Fprintln(os.Stderr, "Clipboard connection did not complete.")
		os.Exit(1)
	}
}
