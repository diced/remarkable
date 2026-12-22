package transport

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
)

const ALPN = "rmuc-v2"
const controlLimit = 1024

// Silence is normal between copies. Let TCP detect a lost route without
// polling the tablet or timing out a healthy, idle clipboard.
func KeepAlive() net.KeepAliveConfig {
	return net.KeepAliveConfig{
		Enable: true, Idle: 30 * time.Second, Interval: 5 * time.Second, Count: 3,
	}
}

const SyncStallLimit = 30 * time.Second

// SyncWriter bounds a stalled chunk, allowing large items to take longer
// while the other end is still making progress.
type SyncWriter struct{ Conn net.Conn }

func (w SyncWriter) Write(p []byte) (int, error) {
	if err := w.Conn.SetWriteDeadline(time.Now().Add(SyncStallLimit)); err != nil {
		return 0, err
	}
	n, err := w.Conn.Write(p)
	if err == nil {
		err = w.Conn.SetWriteDeadline(time.Time{})
	}
	return n, err
}

func Pin(der []byte) string {
	hash := sha256.Sum256(der)
	return hex.EncodeToString(hash[:])
}

// ValidPin accepts the canonical lowercase SHA-256 fingerprint used on disk and on the wire.
func ValidPin(pin string) bool {
	if len(pin) != hex.EncodedLen(sha256.Size) {
		return false
	}
	_, err := hex.DecodeString(pin)
	return err == nil && pin == strings.ToLower(pin)
}

// PeerPin checks the negotiated clipboard protocol and certificate format.
// Callers authorize the returned fingerprint against their own pairing state.
func PeerPin(state tls.ConnectionState) (string, error) {
	if state.NegotiatedProtocol != ALPN || len(state.PeerCertificates) != 1 {
		return "", errors.New("invalid clipboard handshake")
	}
	leaf := state.PeerCertificates[0]
	pub, ok := leaf.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return "", errors.New("invalid clipboard certificate")
	}
	return Pin(leaf.Raw), nil
}

func ComparisonCode(state tls.ConnectionState) (string, error) {
	key, err := state.ExportKeyingMaterial("EXPORTER-rmuc-pair-v2", nil, 4)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%08d", binary.BigEndian.Uint32(key)%100000000), nil
}

type control struct {
	Operation string `json:"op"`
}

func ReadControl(in *bufio.Reader) (string, error) {
	var line []byte
	for {
		part, err := in.ReadSlice('\n')
		if len(line)+len(part) > controlLimit {
			return "", errors.New("oversized control frame")
		}
		line = append(line, part...)
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			return "", err
		}
		var message control
		if json.Unmarshal(line, &message) != nil || message.Operation == "" {
			return "", errors.New("invalid control frame")
		}
		return message.Operation, nil
	}
}

func WriteControl(w io.Writer, op string) error {
	return json.NewEncoder(w).Encode(control{op})
}
