package main

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"io"
	"maps"
	"sync"
	"sync/atomic"
)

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
	out.WriteString(`,"data":"`)
	encoded := base64.NewEncoder(base64.StdEncoding, out)
	if _, err := encoded.Write(item.Data); err != nil {
		return err
	}
	if err := encoded.Close(); err != nil {
		return err
	}
	out.WriteString("\"}\n")
	return out.Flush()
}

func stream(conn io.ReadWriteCloser, h *hub, who side, key string) {
	done := make(chan struct{})
	var once sync.Once
	stop := func() { once.Do(func() { close(done); _ = conn.Close() }) }
	s := &subscriber{make(chan struct{}, 1), stop}
	if !h.attach(who, s, key) {
		stop()
		return
	}
	defer h.detach(who, s)
	defer stop()
	var settingsReply atomic.Bool
	go func() {
		defer stop()
		out := json.NewEncoder(conn)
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
			if item != nil {
				// On reconnect a confirmed item still owns its expiry/clear,
				// but must never replace a newer desktop clipboard.
				if !item.confirmed && writeItem(conn, &item.packet) != nil {
					return
				}
			} else if out.Encode(map[string]string{"op": "clear"}) != nil {
				return
			}
			last = id
		}
	}()
	// ReadBytes collects fragments and allocates the final JSON input once.
	// Include read-ahead from the previous line in the next frame's budget.
	budget := &io.LimitedReader{R: conn}
	in := bufio.NewReaderSize(budget, 8192)
	for {
		budget.N = int64(maxFrame + 1 - in.Buffered())
		line, err := in.ReadBytes('\n')
		if err != nil || len(line) > maxFrame {
			return
		}
		var p packet
		if json.Unmarshal(line, &p) != nil || !h.receive(who, s, p) {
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
