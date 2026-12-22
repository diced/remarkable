//go:build linux || darwin

package relay

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/binary"
	"encoding/hex"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"rmcsv/internal/wire"

	"github.com/gorilla/websocket"
)

type screenTestPipe struct {
	*httptest.ResponseRecorder
	conn net.Conn
}

func (p screenTestPipe) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return p.conn, bufio.NewReadWriter(bufio.NewReader(p.conn), bufio.NewWriter(p.conn)), nil
}

// Exercise the real WebSocket framing, authentication and viewer queue using
// in-memory connections and a disposable tablet identity.
func screenTestStream(t testing.TB) (*websocket.Conn, *liveViewer, ed25519.PrivateKey) {
	t.Helper()
	pub, signer, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.TempDir(), randomID())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	key := viewerKey{hex.EncodeToString(pub), randomID()}
	token := randomID()
	if err := s.register(key.vault, credentials{ReadHash: randomID(), WriteHash: tokenHash(token)}); err != nil {
		t.Fatal(err)
	}
	viewer, ok := s.live.add(key)
	if !ok {
		t.Fatal("cannot add viewer")
	}
	server, client := net.Pipe()
	done := make(chan struct{})
	t.Cleanup(func() {
		client.Close()
		server.Close()
		<-done
	})
	go func() {
		defer close(done)
		req, err := http.ReadRequest(bufio.NewReader(server))
		if err != nil {
			t.Error(err)
			return
		}
		s.ServeHTTP(screenTestPipe{httptest.NewRecorder(), server}, req)
	}()
	dial := websocket.Dialer{
		HandshakeTimeout: 5 * time.Second,
		NetDialContext:   func(context.Context, string, string) (net.Conn, error) { return client, nil },
	}
	url := "ws://fixture.invalid/v2/vaults/" + key.vault + "/screen/publish/" + key.viewer
	peer, _, err := dial.Dial(url, http.Header{"Authorization": {"Bearer " + token}})
	if err != nil {
		t.Fatal(err)
	}
	return peer, viewer, signer
}

func signedScreenPacket(signer ed25519.PrivateKey, size int, value byte) []byte {
	packet := bytes.Repeat([]byte{value}, size)
	binary.BigEndian.PutUint64(packet[:8], uint64(time.Now().UnixMilli()))
	copy(packet[16:wire.ScreenHeader], ed25519.Sign(signer, wire.ScreenSigningBytes(packet)))
	return packet
}

func TestScreenFrames(t *testing.T) {
	for _, invalid := range []string{"signature", "oversize", "text", "interrupted"} {
		t.Run(invalid, func(t *testing.T) {
			peer, viewer, key := screenTestStream(t)
			peer.SetWriteDeadline(time.Now().Add(5 * time.Second))
			// Drain protocol close messages while the publisher is writing.
			closed := make(chan struct{})
			go func() {
				defer close(closed)
				_, _, _ = peer.ReadMessage()
			}()
			defer func() { peer.Close(); <-closed }()
			// Leave all sizes in the viewer queue while the publisher reads
			// and validates subsequent frames using its scratch buffer.
			var want [][]byte
			for i, n := range []int{wire.MaxSignalPacket, 4096 + 140, wire.MaxSignalPacket} {
				packet := signedScreenPacket(key, n, byte(i+1))
				if err := peer.WriteMessage(websocket.BinaryMessage, packet); err != nil {
					t.Fatal(err)
				}
				want = append(want, packet)
			}
			switch invalid {
			case "signature":
				bad := signedScreenPacket(key, 4096+140, 4)
				bad[len(bad)-1] ^= 1
				_ = peer.WriteMessage(websocket.BinaryMessage, bad)
			case "oversize":
				_ = peer.WriteMessage(websocket.BinaryMessage, signedScreenPacket(key, wire.MaxSignalPacket+1, 4))
			case "text":
				_ = peer.WriteMessage(websocket.TextMessage, want[1])
			case "interrupted":
				w, err := peer.NextWriter(websocket.BinaryMessage)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := w.Write(want[0]); err != nil {
					t.Fatal(err)
				}
				peer.Close() // Never send the final fragment.
			}
			select {
			case <-viewer.done:
			case <-time.After(5 * time.Second):
				t.Fatal("invalid frame did not disconnect publisher")
			}
			if len(viewer.packets) != len(want) {
				t.Fatalf("queued %d frames, expected %d", len(viewer.packets), len(want))
			}
			for i, packet := range want {
				if !bytes.Equal(<-viewer.packets, packet) {
					t.Fatalf("frame %d changed while queued", i)
				}
			}
		})
	}
}
