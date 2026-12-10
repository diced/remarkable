package nativescreen

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/pion/ice/v4"
	"github.com/pion/logging"
	"github.com/pion/webrtc/v4"
)

type receiver struct {
	id      string
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	signals chan signal
	display display
}

func newReceiver(parent context.Context) *receiver {
	ctx, cancel := context.WithCancel(parent)
	return &receiver{id: uuid.NewString(), ctx: ctx, cancel: cancel, done: make(chan struct{}), signals: make(chan signal, 32)}
}
func (v *receiver) close() { v.cancel(); <-v.done }

func localPeer() (*webrtc.PeerConnection, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	local := make(map[string]bool)
	for _, addr := range addrs {
		if ip, ok := addr.(*net.IPNet); ok {
			local[ip.IP.String()] = true
		}
	}
	var settings webrtc.SettingEngine
	settings.LoggerFactory = &logging.DefaultLoggerFactory{Writer: io.Discard}
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4, webrtc.NetworkTypeUDP6})
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	settings.SetRemoteIPFilter(func(ip net.IP) bool { return ip.IsLoopback() || local[ip.String()] })
	settings.SetSCTPMaxReceiveBufferSize(maxFrame + 7)
	settings.SetSCTPMaxMessageSize(maxFrame + 7)
	return webrtc.NewAPI(webrtc.WithSettingEngine(settings)).NewPeerConnection(webrtc.Configuration{})
}

// Report fixed stages only. Library errors can embed SDP, ICE credentials or addresses.
func (v *receiver) failed(stage string) {
	if v.ctx.Err() == nil {
		log.Printf("Screen Share: %s", stage)
		v.cancel()
	}
}

func offerFailure(err error) string {
	switch {
	case errors.Is(err, webrtc.ErrSessionDescriptionNoFingerprint):
		return "offer missing DTLS fingerprint"
	case errors.Is(err, webrtc.ErrSessionDescriptionMissingIceUfrag), errors.Is(err, webrtc.ErrSessionDescriptionMissingIcePwd):
		return "offer missing ICE credentials"
	case errors.Is(err, strconv.ErrRange):
		return "offer numeric field out of range"
	case strings.HasPrefix(err.Error(), "sdp:"):
		return "offer SDP syntax rejected"
	default:
		return "offer rejected"
	}
}
func (v *receiver) connect(notify func(map[string]any) bool) {
	defer close(v.done)
	defer v.cancel()
	pc, err := localPeer()
	if err != nil {
		v.failed("could not create local WebRTC peer")
		return
	}
	defer pc.Close()
	ready := make(chan struct{}, 1)
	var attached atomic.Bool
	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		if !attached.CompareAndSwap(false, true) {
			dc.Close()
			return
		}
		dc.OnOpen(func() {
			if dc.Send([]byte("reMarkable\x00\x00")) != nil {
				v.failed("data channel greeting failed")
				return
			}
			select {
			case ready <- struct{}{}:
			default:
			}
		})
		dc.OnMessage(func(m webrtc.DataChannelMessage) {
			if v.ctx.Err() != nil {
				return
			}
			if m.IsString {
				v.failed("unexpected text message on screen channel")
				return
			}
			if err := v.display.receive(m.Data); err != nil {
				if errors.Is(err, io.EOF) {
					v.cancel()
					return
				}
				v.failed("native screen update rejected: " + screenError(err))
			}
		})
		dc.OnClose(func() { v.failed("native screen channel closed") })
		dc.OnError(func(error) { v.failed("native screen channel error") })
	})
	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if state == webrtc.PeerConnectionStateFailed {
			v.failed("local WebRTC transport failed")
		}
	})
	request := func() { notify(map[string]any{"type": "request-offer", "clientId": v.id}) }
	request()
	retry := time.NewTicker(4 * time.Second)
	defer retry.Stop()
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	var pending []webrtc.ICECandidateInit
	var answer string
	for {
		select {
		case <-v.ctx.Done():
			return
		case <-deadline.C:
			v.failed("timed out waiting for screen channel")
			return
		case <-ready:
			log.Print("Screen Share: native data channel open")
			deadline.Stop()
			retry.Stop()
		case <-retry.C:
			if answer == "" {
				request()
			} else {
				sendAnswer(notify, answer)
			}
		case msg := <-v.signals:
			switch msg.Type {
			case "candidate":
				if msg.Candidate == "" {
					continue
				}
				mid := msg.Mid
				if mid == "" {
					mid = "0"
				}
				ice := webrtc.ICECandidateInit{Candidate: msg.Candidate, SDPMid: &mid}
				if pc.RemoteDescription() != nil {
					_ = pc.AddICECandidate(ice) // A single unusable network path does not invalidate the offer.
				} else if len(pending) < 64 {
					pending = append(pending, ice)
				} else {
					return
				}
			case "offer":
				if answer != "" {
					sendAnswer(notify, answer)
					continue
				}
				desc := msg.Description
				if desc == "" {
					desc = msg.SDP
				}
				answer, err = v.answer(pc, desc, pending)
				if err != nil {
					return
				}
				pending = nil
				sendAnswer(notify, answer)
			}
		}
	}
}
func sendAnswer(notify func(map[string]any) bool, sdp string) {
	// The native protocol spells this envelope "webtrc".
	notify(map[string]any{"type": "webtrc", "payload": map[string]string{"type": "answer", "description": sdp}})
}
func (v *receiver) answer(pc *webrtc.PeerConnection, sdp string, pending []webrtc.ICECandidateInit) (string, error) {
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: sdp}); err != nil {
		v.failed(offerFailure(err))
		return "", err
	}
	for _, ice := range pending {
		_ = pc.AddICECandidate(ice)
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		v.failed("could not generate SDP answer")
		return "", err
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(answer); err != nil {
		v.failed("could not apply SDP answer")
		return "", err
	}
	select {
	case <-v.ctx.Done():
		return "", v.ctx.Err()
	case <-time.After(5 * time.Second):
		v.failed("local ICE gathering timed out")
		return "", errors.New("local ICE gathering timed out")
	case <-gathered:
		return pc.LocalDescription().SDP, nil
	}
}
