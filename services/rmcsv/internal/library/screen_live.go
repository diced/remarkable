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

// Older servers expose only the signed snapshot endpoint. Probe new capabilities
// once per native sharing room, not once per frame.
func (p ScreenPublisher) Viewers(ctx context.Context) (snapshot bool, ids []string, supported bool, err error) {
	o := p.Owner
	raw, status, err := request(ctx, &o.Access, o.WriteToken, "GET", "/screen/receivers", nil, 2048)
	if status == http.StatusNotFound {
		return false, nil, false, nil
	}
	if err != nil {
		return false, nil, true, err
	}
	var roster struct {
		Snapshot bool     `json:"snapshot"`
		Viewers  []string `json:"viewers"`
	}
	if json.Unmarshal(raw, &roster) != nil || len(roster.Viewers) > 4 {
		return false, nil, true, errors.New("invalid screen viewer list")
	}
	for _, id := range roster.Viewers {
		if !wire.ValidID(id) {
			return false, nil, true, errors.New("invalid screen viewer")
		}
	}
	return roster.Snapshot, roster.Viewers, true, nil
}

func (p ScreenPublisher) ICEServers(ctx context.Context) json.RawMessage {
	o := p.Owner
	raw, _, err := request(ctx, &o.Access, o.WriteToken, "GET", "/screen/ice", nil, 8192)
	if err != nil || len(raw) == 0 || raw[0] != '[' || !json.Valid(raw) {
		return json.RawMessage("[]")
	}
	return raw
}

// The relay only sees authenticated, encrypted signaling. The browser's fresh
// viewer challenge and the tablet's independent peer ID bind the answer to this
// pairing of WebRTC endpoints, including their DTLS certificate fingerprints.
func (p ScreenPublisher) Signal(ctx context.Context, id, peerID string, messages <-chan []byte, answer func(string)) error {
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
		answered := false
		for {
			kind, box, err := peer.ReadMessage()
			if err != nil || kind != websocket.BinaryMessage {
				return
			}
			if answered {
				continue
			}
			plain, err := vault.Open(o.Key, "screen-answer", box)
			if err != nil {
				return
			}
			var reply struct{ Viewer, Peer, Description string }
			err = json.Unmarshal(plain, &reply)
			clear(plain)
			if err != nil || reply.Viewer != id || reply.Peer != peerID || len(reply.Description) == 0 || len(reply.Description) > 96<<10 {
				return
			}
			answered = true
			answer(reply.Description)
		}
	}()
	key := ed25519.NewKeyFromSeed(o.SigningSeed)
	defer clear(key)
	pulse := time.NewTicker(8 * time.Second)
	defer pulse.Stop()
	for sequence := uint64(1); ; sequence++ {
		var msg []byte
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-closed:
			return errors.New("viewer disconnected")
		case <-pulse.C:
		case msg = <-messages:
		}
		if len(msg) > wire.MaxSignalData-40 {
			return errors.New("screen signal too large")
		}
		body := make([]byte, 40+len(msg))
		copy(body, challenge)
		binary.BigEndian.PutUint64(body[32:40], sequence)
		copy(body[40:], msg)
		packet, err := screenPacket(o, key, "screen-signal", body)
		clear(body)
		if err != nil {
			return err
		}
		peer.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if err := peer.WriteMessage(websocket.BinaryMessage, packet); err != nil {
			return err
		}
	}
}
