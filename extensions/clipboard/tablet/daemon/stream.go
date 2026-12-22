package main

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"io"
	"maps"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"rmcsv/clipboard/internal/transport"
)

// SyncWriter arms a fresh timeout on every chunk. Once an incomplete line
// is cancelled, no chunk may extend or clear the expired write deadline.
type frameWriter struct {
	net.Conn
	mu        sync.Mutex
	cancelled bool
}

func (w *frameWriter) SetWriteDeadline(at time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cancelled {
		return net.ErrClosed
	}
	return w.Conn.SetWriteDeadline(at)
}

func (w *frameWriter) interrupt() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.cancelled = true
	now := time.Now()
	return w.Conn.SetWriteDeadline(now) == nil && w.Conn.SetReadDeadline(now.Add(transport.SyncStallLimit)) == nil
}

// Large screenshots would otherwise require JSON's encoder to build a second
// complete, base64-sized copy before writing any of it to the socket.
func writeItem(w io.Writer, item *packet) error {
	const bufferSize = 32 << 10
	if len(item.Data) <= bufferSize {
		return json.NewEncoder(w).Encode(item)
	}
	fields := *item
	fields.Data = nil
	header, err := json.Marshal(&fields)
	if err != nil {
		return err
	}
	out := bufio.NewWriterSize(w, bufferSize)
	// The header is the packet object with the optional data field omitted.
	// bufio.Writer keeps the first error and reports it on Flush.
	out.Write(header[:len(header)-1])
	out.WriteString(dataPrefix)
	encoded := base64.NewEncoder(base64.StdEncoding, out)
	if _, err := encoded.Write(item.Data); err != nil {
		return err
	}
	if err := encoded.Close(); err != nil {
		return err
	}
	out.WriteString(dataSuffix)
	return out.Flush()
}

func stream(conn net.Conn, h *hub, who side, key string) {
	done := make(chan struct{})
	var once sync.Once
	stop := func() { once.Do(func() { close(done); _ = conn.Close() }) }
	s := newSubscriber(stop)
	s.writer = &frameWriter{Conn: conn}
	writer := transport.SyncWriter{Conn: s.writer}
	if !h.attach(who, s, key) {
		stop()
		return
	}
	defer h.detach(who, s)
	defer stop()
	var settingsReply atomic.Bool
	go func() {
		// When only the write was cancelled, the active reader owns close.
		var draining bool
		defer func() {
			if !draining {
				stop()
			}
		}()
		out := json.NewEncoder(writer)
		last := "!"
		var previousState map[string]any
		for {
			select {
			case <-done:
				return
			case <-s.wake:
			}
			requested := settingsReply.Swap(false)
			state, item := h.snapshot(who)
			// Snapshot state contains scalar metadata only.
			if requested || !maps.Equal(state, previousState) {
				if out.Encode(state) != nil {
					return
				}
				previousState = state
			}
			id := ""
			if item != nil {
				id = item.ID
			}
			if last == id {
				continue
			}
			if item == nil {
				if out.Encode(map[string]string{"op": "clear"}) != nil {
					return
				}
			} else if !item.confirmed {
				// A confirmed copy still owns its expiry/clear on reconnect.
				// Only an unconfirmed copy can be delivered again.
				if !h.beginDelivery(who, s, item) {
					continue
				}
				err := writeItem(writer, &item.packet)
				draining = h.finishDelivery(s)
				if draining || err != nil {
					return
				}
			}
			last = id
		}
	}()
	// Include read-ahead from the previous line in the next frame's budget.
	budget := &io.LimitedReader{R: conn}
	in := bufio.NewReaderSize(budget, frameBufferSize)
	for {
		budget.N = int64(maxFrame + 1 - in.Buffered())
		// Order a frame when we start reading its line. Wait for input so
		// idle streams survive policy changes. Read-ahead behind a previous
		// frame gets its own turn only after that frame has been handled.
		if _, err := in.Peek(1); err != nil {
			return
		}
		started := h.beginRead(s)
		var p packet
		if started == 0 || readFrame(in, &p) != nil || !h.receiveFrame(who, s, p, started) || !h.finishRead(s) {
			return
		}
		if p.Op == "settings" {
			// Rapid toggles can return to the last advertised state before
			// the writer wakes. Always acknowledge the final setting.
			settingsReply.Store(true)
			s.notify()
		}
	}
}
