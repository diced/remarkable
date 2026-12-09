package main

import (
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixture(id, text string, manual bool) packet {
	data := []byte(text)
	return packet{Op: "item", ID: id, Kind: "text", Data: data, Hash: digest("text", data), Expires: time.Now().Unix() + 100, Manual: manual}
}
func TestConsentReplayExpiryAndReconnect(t *testing.T) {
	dir := t.TempDir()
	h, err := newHub(dir, "peer")
	if err != nil {
		t.Fatal(err)
	}
	left := &subscriber{make(chan struct{}, 1), func() {}}
	right := &subscriber{make(chan struct{}, 1), func() {}}
	if h.attach(mac, left, "other") || !h.attach(mac, left, "peer") || !h.attach(tablet, right, "") {
		t.Fatal("admission")
	}
	a := fixture("aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa", "first", false)
	b := fixture("bbbbbbbb-bbbb-4bbb-bbbb-bbbbbbbbbbbb", "second", true)
	h.receive(mac, left, a)
	if _, v := h.snapshot(tablet); v != nil {
		t.Fatal("automatic before opt-in")
	}
	h.receive(mac, left, b)
	if _, v := h.snapshot(tablet); v == nil || v.ID != b.ID {
		t.Fatal("manual")
	}
	if _, v := h.snapshot(mac); v != nil {
		t.Fatal("echo")
	}
	enabled := true
	h.receive(tablet, right, packet{Op: "settings", TransparentSelection: &enabled})
	if state, v := h.snapshot(tablet); state["transparentSelection"] != true || v == nil || v.ID != b.ID {
		t.Fatal("changing the PNG background should preserve the shared clipboard")
	}
	reloaded, err := newHub(dir, "peer")
	if err != nil || !reloaded.policy.TransparentSelection {
		t.Fatal("selection background did not survive a restart")
	}
	h.receive(tablet, right, packet{Op: "settings", Auto: &enabled})
	h.receive(mac, left, a)
	repeated := a
	repeated.ID = "cccccccc-cccc-4ccc-accc-cccccccccccc"
	h.receive(tablet, right, repeated)
	h.receive(mac, left, b)
	if _, v := h.snapshot(tablet); v == nil || v.ID != a.ID {
		t.Fatal("duplicate or replay displaced latest")
	}
	h.detach(tablet, right)
	h.attach(tablet, right, "")
	if _, v := h.snapshot(tablet); v == nil || v.ID != a.ID {
		t.Fatal("reconnect")
	}
	h.Lock()
	h.expireLocked(a.Expires + 1)
	h.Unlock()
	if _, v := h.snapshot(tablet); v != nil {
		t.Fatal("expiry")
	}
	h.receive(mac, left, packet{Op: "settings", Paused: &enabled})
	h.receive(mac, left, b)
	if _, v := h.snapshot(tablet); v != nil {
		t.Fatal("pause")
	}
	restarted, err := newHub(dir, "peer")
	if err != nil || !restarted.policy.Paused || restarted.latest != nil {
		t.Fatal("settings persistence")
	}
	different, err := newHub(dir, "new-peer")
	if err != nil || different.policy.Auto {
		t.Fatal("new identity inherited consent")
	}
	files, _ := os.ReadDir(dir)
	if len(files) != 1 || files[0].Name() != "settings.json" {
		t.Fatal("unexpected retained files")
	}
	bytes, _ := os.ReadFile(filepath.Join(dir, "settings.json"))
	if string(bytes) == "" {
		t.Fatal("missing settings")
	}
}
func TestExpiryWakesOnlyForOutstandingItems(t *testing.T) {
	h, err := newHub(t.TempDir(), "peer")
	if err != nil {
		t.Fatal(err)
	}
	s := &subscriber{make(chan struct{}, 1), func() {}}
	h.attach(mac, s, "peer")
	first := fixture("aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa", "first", true)
	second := fixture("bbbbbbbb-bbbb-4bbb-bbbb-bbbbbbbbbbbb", "second", true)
	now := time.Now().Unix()
	first.Expires, second.Expires = now+3, now+1
	h.receive(mac, s, first)
	h.receive(mac, s, second)
	// Observe the timer directly. Reading a snapshot can also perform overdue cleanup.
	deadline := time.After(5 * time.Second)
	for {
		h.Lock()
		expired := h.latest == nil
		h.Unlock()
		if expired {
			break
		}
		select {
		case <-s.wake:
		case <-deadline:
			t.Fatal("current payload did not expire while idle")
		}
	}
	h.Lock()
	if _, present := h.seen[first.ID]; !present || h.nextExpiry != first.Expires {
		h.Unlock()
		t.Fatal("longer-lived replay ID lost its deadline")
	}
	h.Unlock()
	time.Sleep(time.Until(time.Unix(first.Expires, 0)) + 100*time.Millisecond)
	h.Lock()
	defer h.Unlock()
	if len(h.seen) != 0 || h.expiry != nil || h.nextExpiry != 0 {
		t.Fatal("timer remained armed after final expiry")
	}
}

func TestStreamAcceptsLargeAndSmallFrames(t *testing.T) {
	h, err := newHub(t.TempDir(), "peer")
	if err != nil {
		t.Fatal(err)
	}
	sidecar := &subscriber{make(chan struct{}, 1), func() {}}
	h.attach(tablet, sidecar, "")
	server, client := net.Pipe()
	defer client.Close()
	go stream(server, h, mac, "peer")
	go io.Copy(io.Discard, client)
	enc := json.NewEncoder(client)
	for _, item := range []packet{
		fixture("aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa", strings.Repeat("a", 256*1024), true),
		fixture("bbbbbbbb-bbbb-4bbb-bbbb-bbbbbbbbbbbb", "small", true),
	} {
		if err := enc.Encode(item); err != nil {
			t.Fatal(err)
		}
		deadline := time.After(3 * time.Second)
		for {
			if _, got := h.snapshot(tablet); got != nil && got.ID == item.ID && len(got.Data) == len(item.Data) {
				break
			}
			select {
			case <-sidecar.wake:
			case <-deadline:
				t.Fatal("frame did not arrive")
			}
		}
	}
	h.refreshPeer("")
}

func TestMalformedItems(t *testing.T) {
	now := time.Now().Unix()
	p := fixture("bbbbbbbb-bbbb-4bbb-bbbb-bbbbbbbbbbbb", "body", true)
	if !validItem(p, now) {
		t.Fatal("good item rejected")
	}
	p.Hash = "wrong"
	if validItem(p, now) {
		t.Fatal("digest")
	}
	p.Kind = "png"
	p.Hash = digest(p.Kind, p.Data)
	if validItem(p, now) {
		t.Fatal("fake image")
	}
	p.Kind = "url"
	p.Data = []byte("file:///tmp/private")
	p.Hash = digest(p.Kind, p.Data)
	if validItem(p, now) {
		t.Fatal("local file")
	}
	p.Kind = "text"
	p.Hash = digest(p.Kind, p.Data)
	p.Expires = now
	if validItem(p, now) {
		t.Fatal("expired")
	}
}
