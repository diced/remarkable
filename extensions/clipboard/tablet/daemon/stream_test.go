package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"rmcsv/clipboard/internal/transport"
)

type clipboardStream struct {
	io.Reader
	io.Writer
	io.Closer
}

func (clipboardStream) LocalAddr() net.Addr              { return nil }
func (clipboardStream) RemoteAddr() net.Addr             { return nil }
func (clipboardStream) SetDeadline(time.Time) error      { return nil }
func (clipboardStream) SetReadDeadline(time.Time) error  { return nil }
func (clipboardStream) SetWriteDeadline(time.Time) error { return nil }

// A synthetic frame starts independently of the attached stream reader.
func (h *hub) startFrame() uint64 { return h.beginRead(&subscriber{}) }

func testSender(t testing.TB, who side) (*hub, *subscriber) {
	t.Helper()
	h, err := newHub(t.TempDir(), "peer")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.refreshPeer("") })
	s := newSubscriber(func() {})
	if !h.attach(who, s, "peer") {
		t.Fatal("attach failed")
	}
	return h, s
}

// Run a competing operation at a precise point between reads, without sleeps.
type betweenReads func()

func (f betweenReads) Read([]byte) (int, error) {
	f()
	return 0, io.EOF
}

func TestSplitFrameAdmission(t *testing.T) {
	first := fixture("aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa", strings.Repeat("a", 256<<10), true)
	fresh := fixture("cccccccc-cccc-4ccc-accc-cccccccccccc", "fresh", true)
	var frame, next bytes.Buffer
	if writeItem(&frame, &first) != nil || writeItem(&next, &fresh) != nil {
		t.Fatal("frame creation")
	}
	for _, action := range []string{"pause-resume", "ttl", "automatic", "peer", "replacement", "background"} {
		t.Run(action, func(t *testing.T) {
			h, s := testSender(t, mac)
			interrupt := betweenReads(func() {
				yes, no, ttl := true, false, 30
				send := func(p packet) {
					if !h.receive(mac, s, p) {
						t.Fatal("interrupt failed")
					}
				}
				switch action {
				case "pause-resume":
					send(packet{Op: "settings", Paused: &yes})
					send(packet{Op: "settings", Paused: &no})
				case "ttl":
					send(packet{Op: "settings", TTL: &ttl})
				case "automatic":
					send(packet{Op: "settings", Auto: &yes})
				case "peer":
					h.refreshPeer("")
					h.refreshPeer("other")
				case "replacement":
					send(fixture("bbbbbbbb-bbbb-4bbb-bbbb-bbbbbbbbbbbb", "newer", true))
				case "background":
					h.Lock()
					sub := h.peers[tablet]
					h.Unlock()
					if !h.receive(tablet, sub, packet{Op: "settings", TransparentSelection: &yes}) {
						t.Fatal("selection background")
					}
				}
			})
			check := betweenReads(func() {
				_, old := h.snapshot(mac)
				if (old != nil) != (action == "background") {
					t.Fatal("incorrect admission across state change")
				}
				if _, newer := h.snapshot(tablet); action == "replacement" && newer == nil {
					t.Fatal("lost newer item")
				}
				h.Lock()
				_, remembered := h.seen[first.ID]
				h.Unlock()
				if remembered != (action == "replacement" || action == "background") {
					t.Fatal("replay ID crossed a policy or peer reset")
				}
			})
			r := io.MultiReader(bytes.NewReader(frame.Bytes()[:64000]), interrupt,
				bytes.NewReader(frame.Bytes()[64000:]), check, bytes.NewReader(next.Bytes()))
			stream(clipboardStream{r, io.Discard, io.NopCloser(r)}, h, tablet, "")
			if _, item := h.snapshot(mac); item == nil || item.ID != fresh.ID {
				t.Fatal("fresh copy lost after interrupted transfer")
			}
		})
	}
}

func TestTruncatedFrameCanRetrySameID(t *testing.T) {
	h, _ := testSender(t, mac)
	item := fixture("aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa", strings.Repeat("a", 128<<10), true)
	var wire bytes.Buffer
	if err := writeItem(&wire, &item); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{32, wire.Len() - 1, wire.Len()} {
		r := bytes.NewReader(wire.Bytes()[:n])
		stream(clipboardStream{r, io.Discard, io.NopCloser(r)}, h, tablet, "")
		_, got := h.snapshot(mac)
		if n < wire.Len() && got != nil {
			t.Fatal("truncated item delivered")
		}
		if n == wire.Len() && (got == nil || got.ID != item.ID) {
			t.Fatal("retry lost after a truncated item")
		}
	}
}

func openPeer(t *testing.T, h *hub, who side) net.Conn {
	t.Helper()
	server, client := net.Pipe()
	if err := client.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	go stream(server, h, who, "peer")
	t.Cleanup(func() { client.Close() })
	return client
}

func readPacket(t *testing.T, in *json.Decoder) packet {
	t.Helper()
	var p packet
	if err := in.Decode(&p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBlockedStateWriteRechecksDelivery(t *testing.T) {
	for _, action := range []string{"pause", "clear", "replace"} {
		t.Run(action, func(t *testing.T) {
			h, s := testSender(t, tablet)
			old := fixture("aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa", "old", true)
			h.receive(tablet, s, old)
			client := openPeer(t, h, mac)
			// net.Pipe blocks the writer until we read the rest of the state.
			var prefix [1]byte
			if _, err := io.ReadFull(client, prefix[:]); err != nil {
				t.Fatal(err)
			}
			yes := true
			switch action {
			case "pause":
				h.receive(tablet, s, packet{Op: "settings", Paused: &yes})
			case "clear":
				h.receive(tablet, s, packet{Op: "clear", ID: old.ID})
			case "replace":
				h.receive(tablet, s, fixture("bbbbbbbb-bbbb-4bbb-bbbb-bbbbbbbbbbbb", "new", true))
			}
			in := json.NewDecoder(io.MultiReader(bytes.NewReader(prefix[:]), client))
			if readPacket(t, in).Op != "state" {
				t.Fatal("missing state")
			}
			if action == "pause" && readPacket(t, in).Op != "state" {
				t.Fatal("missing paused state")
			}
			got := readPacket(t, in)
			if action == "replace" {
				if got.Op != "item" || string(got.Data) != "new" {
					t.Fatal("incorrect replacement")
				}
			} else if got.Op != "clear" {
				t.Fatal("stale delivery")
			}
		})
	}
}

func TestInterruptedItemWriteEndsWithoutDelimiter(t *testing.T) {
	for _, tc := range []struct {
		action   string
		from, to side
		size     int
	}{
		{"pause", tablet, mac, 384 << 10},
		{"clear", tablet, mac, 384 << 10},
		{"replace", tablet, mac, 384 << 10},
		{"expire", tablet, mac, 384 << 10},
		{"pause", mac, tablet, 32},
		{"clear", mac, tablet, 32 << 10},
		{"replace", mac, tablet, 32<<10 + 1},
		{"expire", tablet, mac, 32},
	} {
		t.Run(tc.action, func(t *testing.T) {
			h, s := testSender(t, tc.from)
			old := fixture("aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa", strings.Repeat("x", tc.size), true)
			fresh := fixture("bbbbbbbb-bbbb-4bbb-bbbb-bbbbbbbbbbbb", "newer", true)
			h.receive(tc.from, s, old)
			client := openPeer(t, h, tc.to)
			in := bufio.NewReader(client)
			if _, err := in.ReadBytes('\n'); err != nil {
				t.Fatal(err)
			}
			// net.Pipe keeps the writer blocked. Include the case where the
			// final write is already in progress and only its newline remains.
			n := 64 << 10
			if tc.action == "clear" || tc.size <= n {
				var line bytes.Buffer
				if err := writeItem(&line, &old); err != nil {
					t.Fatal(err)
				}
				n = line.Len() - 1
			}
			// Read directly so bufio cannot read ahead into the delimiter.
			if _, err := io.ReadFull(client, make([]byte, n)); err != nil {
				t.Fatal(err)
			}
			switch tc.action {
			case "pause":
				yes := true
				h.receive(tc.from, s, packet{Op: "settings", Paused: &yes})
			case "clear":
				h.receive(tc.from, s, packet{Op: "clear", ID: old.ID})
			case "replace":
				h.receive(tc.from, s, fresh)
			case "expire":
				h.Lock()
				h.expireLocked(old.Expires)
				h.Unlock()
			}
			if _, err := in.ReadBytes('\n'); err != io.EOF {
				t.Fatalf("interrupted frame should end with EOF, got %v", err)
			}
			next := json.NewDecoder(openPeer(t, h, tc.to))
			if readPacket(t, next).Op != "state" {
				t.Fatal("missing reconnect state")
			}
			got := readPacket(t, next)
			if tc.action == "replace" {
				if got.Op != "item" || got.ID != fresh.ID {
					t.Fatal("replacement lost")
				}
			} else if got.Op != "clear" {
				t.Fatal("interrupted item repeated")
			}
		})
	}
}

func TestInterruptedOutputFinishesOnlyNewerInput(t *testing.T) {
	for _, tc := range []struct {
		action   string
		from, to side
	}{
		{"expire", tablet, mac},
		{"replace", mac, tablet},
		{"pause", tablet, mac},
		{"revoke", mac, tablet},
		{"overtaken", tablet, mac},
	} {
		t.Run(tc.action, func(t *testing.T) {
			h, s := testSender(t, tc.from)
			old := fixture("aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa", strings.Repeat("a", 128<<10), true)
			replacement := fixture("bbbbbbbb-bbbb-4bbb-bbbb-bbbbbbbbbbbb", "replacement", true)
			newer := fixture("cccccccc-cccc-4ccc-accc-cccccccccccc", strings.Repeat("c", 128<<10), true)
			extra := fixture("dddddddd-dddd-4ddd-addd-dddddddddddd", "read-ahead", true)
			old.Expires -= 60
			h.receive(tc.from, s, old)
			server, client := net.Pipe()
			defer client.Close()
			client.SetDeadline(time.Now().Add(5 * time.Second))
			if tc.to == mac {
				server = prefacedStream{server, bufio.NewReaderSize(server, 1024), server}
			}
			go stream(server, h, tc.to, "peer")
			in := bufio.NewReader(client)
			if _, err := in.ReadBytes('\n'); err != nil {
				t.Fatal(err)
			}
			const partial = 64 << 10
			if _, err := io.ReadFull(in, make([]byte, partial)); err != nil {
				t.Fatal(err)
			}
			// Leave the old write blocked. A second copy starts on that side
			// before the other peer sends a newer one in the opposite direction.
			started := h.startFrame()
			var wire bytes.Buffer
			if writeItem(&wire, &newer) != nil || writeItem(&wire, &extra) != nil {
				t.Fatal("frame creation")
			}
			if _, err := client.Write(wire.Next(partial)); err != nil {
				t.Fatal(err)
			}
			switch tc.action {
			case "expire":
				h.Lock()
				h.expireLocked(old.Expires)
				h.Unlock()
			case "overtaken":
				h.receive(tc.from, s, replacement)
			default:
				h.receiveFrame(tc.from, s, replacement, started)
			}
			want := tc.action == "expire" || tc.action == "replace"
			switch tc.action {
			case "pause":
				yes := true
				h.receive(tc.from, s, packet{Op: "settings", Paused: &yes})
			case "revoke":
				h.refreshPeer("")
			}
			if want {
				// Both delimiters fit in the final read. Ignore the second line.
				if _, err := client.Write(wire.Bytes()); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := in.ReadBytes('\n'); err != io.EOF {
				t.Fatalf("stale output should end without a delimiter, got %v", err)
			}
			_, got := h.snapshot(tc.from)
			if want && (got == nil || got.ID != newer.ID) || !want && got != nil {
				t.Fatal("wrong copy after crossing transfers")
			}
		})
	}
}

func TestInterruptedStreamDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, client := net.Pipe()
		defer server.Close()
		defer client.Close()
		w := &frameWriter{Conn: server}
		start := time.Now()
		if !w.interrupt() {
			t.Fatal("failed to interrupt")
		}
		if err := w.SetWriteDeadline(time.Time{}); !errors.Is(err, net.ErrClosed) {
			t.Fatal("cancelled write could clear its deadline")
		}
		out := transport.SyncWriter{Conn: w}
		if _, err := out.Write([]byte("\n")); !errors.Is(err, net.ErrClosed) {
			t.Fatal("a new chunk could override cancellation")
		}
		var one [1]byte
		if _, err := server.Read(one[:]); !errors.Is(err, os.ErrDeadlineExceeded) || time.Since(start) != transport.SyncStallLimit {
			t.Fatalf("stalled input ended after %v with %v", time.Since(start), err)
		}
	})
}

func TestFailedWriteRetriesUntilDesktopAck(t *testing.T) {
	h, s := testSender(t, tablet)
	p := fixture("aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa", strings.Repeat("x", 256<<10), true)
	h.receive(tablet, s, p)
	client := openPeer(t, h, mac)
	var firstChunk [512]byte
	if _, err := io.ReadFull(client, firstChunk[:]); err != nil {
		t.Fatal(err)
	}
	client.Close()
	retry := openPeer(t, h, mac)
	in := json.NewDecoder(retry)
	if readPacket(t, in).Op != "state" || !bytes.Equal(readPacket(t, in).Data, p.Data) {
		t.Fatal("failed write did not retry")
	}
	_, before := h.snapshot(mac)
	if before == nil || before.confirmed {
		t.Fatal("write acknowledged prematurely")
	}
	if err := json.NewEncoder(retry).Encode(packet{Op: "ack", ID: p.ID}); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(3 * time.Second)
	for {
		if state, _ := h.snapshot(tablet); state["ack"] == p.ID {
			break
		}
		select {
		case <-s.wake:
		case <-deadline:
			t.Fatal("ack not received")
		}
	}
	if _, receipt := h.snapshot(mac); receipt == nil || !receipt.confirmed || receipt.Data != nil || before.Data == nil {
		t.Fatal("ack did not release the payload while preserving the in-flight snapshot")
	}
	retry.Close()
	in = json.NewDecoder(openPeer(t, h, mac))
	if readPacket(t, in).Op != "state" {
		t.Fatal("missing reconnect state")
	}
	h.receive(tablet, s, packet{Op: "clear", ID: p.ID})
	if readPacket(t, in).Op != "clear" {
		t.Fatal("confirmed payload repeated")
	}
}

func TestAckBeforeWriterReturns(t *testing.T) {
	first := fixture("aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa", "first", true)
	next := fixture("bbbbbbbb-bbbb-4bbb-bbbb-bbbbbbbbbbbb", "second", true)
	for _, ack := range []string{first.ID, "cccccccc-cccc-4ccc-accc-cccccccccccc"} {
		h, sender := testSender(t, tablet)
		stopped := false
		desktop := newSubscriber(func() { stopped = true })
		h.attach(mac, desktop, "peer")
		h.receive(tablet, sender, first)
		_, item := h.snapshot(mac)
		if item == nil || !h.beginDelivery(mac, desktop, item) {
			t.Fatal("missing first delivery")
		}
		// The reader can process a receipt before the writer runs again.
		h.receive(mac, desktop, packet{Op: "ack", ID: ack})
		h.receive(tablet, sender, next)
		h.finishDelivery(desktop)
		if stopped != (ack != first.ID) {
			t.Fatal("only a matching receipt should keep the stream open")
		}
		if _, got := h.snapshot(mac); got == nil || got.ID != next.ID || got.confirmed {
			t.Fatal("wrong delivery after replacement")
		}
	}
}

func BenchmarkPNGReplay(b *testing.B) {
	h, s := testSender(b, mac)
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewGray(image.Rect(0, 0, 3200, 2500))); err != nil {
		b.Fatal(err)
	}
	p := fixture("aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa", "", true)
	p.Kind, p.Data = "png", encoded.Bytes()
	p.Hash = digest(p.Kind, p.Data)
	if !h.receive(mac, s, p) {
		b.Fatal("image rejected")
	}
	b.ReportAllocs()
	for b.Loop() {
		if !h.receive(mac, s, p) {
			b.Fatal("replay closed stream")
		}
	}
}
