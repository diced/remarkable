package library

import (
	"context"
	"crypto/ed25519"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"rmcsv/internal/vault"
	"rmcsv/internal/wire"

	"github.com/gorilla/websocket"
)

func (p ScreenPublisher) Viewers(ctx context.Context) ([]string, error) {
	o := p.Owner
	raw, _, err := request(ctx, &o.Access, o.WriteToken, "GET", "/screen/receivers", nil, 2048)
	if err != nil {
		return nil, err
	}
	var roster struct {
		Viewers []string `json:"viewers"`
	}
	if json.Unmarshal(raw, &roster) != nil || len(roster.Viewers) > 4 {
		return nil, errors.New("invalid screen viewer list")
	}
	for _, id := range roster.Viewers {
		if !wire.ValidID(id) {
			return nil, errors.New("invalid screen viewer")
		}
	}
	return roster.Viewers, nil
}

func (p ScreenPublisher) ICEServers(ctx context.Context) json.RawMessage {
	o := p.Owner
	raw, _, err := request(ctx, &o.Access, o.WriteToken, "GET", "/screen/ice", nil, 8192)
	if err != nil || len(raw) == 0 || raw[0] != '[' || !json.Valid(raw) {
		return json.RawMessage("[]")
	}
	return raw
}

// The viewer challenge and tablet peer ID bind the browser reply to this
// session. It can contain a WebRTC answer or a request for native display data.
func (p ScreenPublisher) Signal(ctx context.Context, id, peerID string, messages <-chan []byte, answer func(string), startRelay func()) error {
	o := p.Owner
	challenge, err := wire.DecodeID(id)
	if err != nil || len(o.SigningSeed) != ed25519.SeedSize {
		return errors.New("invalid screen identity")
	}
	u, err := vault.ParseServiceURL(o.URL)
	if err != nil {
		return err
	}
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	u.Path = strings.TrimSuffix(u.Path, "/") + "/v2/vaults/" + o.Vault + "/screen/publish/" + id
	headers := http.Header{"Authorization": []string{"Bearer " + o.WriteToken}}
	dial := websocket.Dialer{HandshakeTimeout: 5 * time.Second, Proxy: http.ProxyFromEnvironment}
	peer, res, err := dial.DialContext(ctx, u.String(), headers)
	if err != nil {
		if res != nil {
			res.Body.Close()
		}
		return err
	}
	defer peer.Close()
	stop := context.AfterFunc(ctx, func() { peer.Close() })
	defer stop()
	closed := make(chan struct{})
	peer.SetReadLimit(wire.MaxSignalPacket)
	go func() {
		defer close(closed)
		answered, relaying := false, false
		for {
			kind, box, err := peer.ReadMessage()
			if err != nil || kind != websocket.BinaryMessage {
				return
			}
			if relaying {
				continue
			}
			plain, err := vault.Open(o.Key, "screen-answer", box)
			if err != nil {
				return
			}
			var reply struct{ Viewer, Peer, Description, Mode string }
			err = json.Unmarshal(plain, &reply)
			clear(plain)
			if err != nil || reply.Viewer != id || reply.Peer != peerID {
				return
			}
			if reply.Mode == "relay" && reply.Description == "" {
				relaying = true
				startRelay()
				continue
			}
			if reply.Mode != "" || len(reply.Description) == 0 || len(reply.Description) > 96<<10 {
				return
			}
			if answered {
				continue
			}
			answered = true
			answer(reply.Description)
		}
	}()
	key := ed25519.NewKeyFromSeed(o.SigningSeed)
	defer clear(key)
	// Leave clock skew and network jitter room inside the signed packet lifetime.
	// Active screen updates already serve as heartbeats.
	const heartbeat = wire.ScreenLifetime / 4
	pulse := time.NewTimer(heartbeat)
	defer pulse.Stop()
	body := make([]byte, 40)
	copy(body, challenge)
	for sequence := uint64(1); ; sequence++ {
		var msg []byte
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-closed:
			return errors.New("viewer disconnected")
		case <-pulse.C:
		case data, ok := <-messages:
			if !ok {
				return nil
			}
			msg = data
		}
		if len(msg) > wire.MaxSignalData-40 {
			return errors.New("screen signal too large")
		}
		binary.BigEndian.PutUint64(body[32:40], sequence)
		body = append(body[:40], msg...)
		packet, err := screenPacket(o, key, body)
		clear(body[40:])
		if err != nil {
			return err
		}
		peer.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if err := peer.WriteMessage(websocket.BinaryMessage, packet); err != nil {
			return err
		}
		pulse.Reset(heartbeat)
	}
}
