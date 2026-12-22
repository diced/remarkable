//go:build linux || darwin

package relay

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"rmcsv/internal/wire"
)

func TestTabletShareRefresh(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	encode := func(v any) []byte {
		t.Helper()
		b, err := json.Marshal(v)
		check(err)
		return b
	}
	store, err := Open(t.TempDir(), randomID())
	check(err)
	defer store.Close()
	m := &mcpService{store: store, origin: "https://notes.example", uploads: make(chan struct{}, 2)}
	pub, key, err := ed25519.GenerateKey(nil)
	check(err)
	vault := hex.EncodeToString(pub)
	reader, writer := randomID(), randomID()
	check(store.register(vault, credentials{ReadHash: tokenHash(reader), WriteHash: tokenHash(writer)}))
	check(store.putObject(vault, tokenHash("opaque"), strings.NewReader("opaque")))
	commit := func(prev wire.Head) wire.Head {
		t.Helper()
		h := wire.Head{Vault: vault, Sequence: prev.Sequence + 1, Parent: prev.ID(), Manifest: tokenHash("opaque")}
		signed, err := h.SigningBytes()
		check(err)
		h.Signature = ed25519.Sign(key, signed)
		check(store.commit(vault, h))
		return h
	}
	head := commit(wire.Head{})
	route := "/v2/vaults/" + vault + "/chatgpt"
	inkURL := "/v2/vaults/" + vault + "/handwriting"
	var inkCursor string
	browser := "/mcp/connection?vault=" + vault
	handler, err := store.WithMCP("", store)
	check(err)
	request := func(method, path, token string, body []byte, want int) []byte {
		t.Helper()
		r := httptest.NewRequest(method, m.origin+path, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		if strings.HasPrefix(path, inkURL) && method != "GET" {
			r.Header.Set("X-Rmcsv-Index", inkCursor)
		}
		if path == browser {
			r.Header.Set("Origin", m.origin)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s returned %d, expected %d", method, path, w.Code, want)
		}
		return w.Body.Bytes()
	}
	request("GET", route, writer, nil, 404)
	handler = m.handler(store)
	request("GET", route, writer, nil, 204)
	request("GET", route, reader, nil, 401)
	request("PUT", route, reader, nil, 401)
	request("GET", route+"?extra", writer, nil, 404)
	cursor := func() string {
		t.Helper()
		return string(request("GET", "/v2/vaults/"+vault+"/proposals/watch/"+randomID(), writer, nil, 200))
	}
	empty := cursor()
	wait := make(chan struct{})
	store.proposalWake.Store(vault, wait)

	approval := chatApproval{Vault: vault, Recipient: randomID(), Connection: randomID(), Mode: "catalog",
		Capability: randomID(), Expires: new(time.Now().Add(time.Hour).Unix()), AutoProof: randomID(), All: true}
	capability, err := wire.DecodeID(approval.Capability)
	check(err)
	seal := func(all bool) []byte {
		t.Helper()
		s := wire.MCPSnapshot{All: all, Base: base64.StdEncoding.EncodeToString(head.Signature), Created: time.Now().UnixMilli(), Documents: []wire.MCPDocument{}}
		box, err := s.Seal(vault, approval.Connection, capability)
		check(err)
		return box
	}
	approval.Snapshot = seal(true)
	for _, proof := range []string{"", strings.Repeat("A", 64)} {
		invalid := approval
		invalid.AutoProof = proof
		if _, err := m.approvedGrant(invalid); err == nil {
			t.Fatal("accepted full sharing without a valid proof")
		}
	}
	invalid := approval
	invalid.All = false
	if _, err := m.approvedGrant(invalid); err == nil {
		t.Fatal("accepted inconsistent sharing permissions")
	}
	g, err := m.approvedGrant(approval)
	check(err)
	check(m.saveGrant(vault, &g, approval.Snapshot))
	select {
	case <-wait:
	default:
		t.Fatal("auto opt-in did not wake the tablet")
	}
	first := cursor()
	if first == empty || !wire.ValidID(first) {
		t.Fatal("auto opt-in did not change the cursor")
	}
	if !bytes.Contains(request("GET", browser, reader, nil, 200), []byte(`"all":true`)) {
		t.Fatal("missing all-pages status")
	}
	get := func() wire.MCPRefresh {
		t.Helper()
		var r wire.MCPRefresh
		check(decodeRecordBytes(request("GET", route, writer, nil, 200), &r))
		return r
	}
	update := get()
	if update.Head != head.ID() || update.Connection != g.Connection || update.Mode != g.Mode || update.Expires != g.expires() ||
		update.SnapshotID != g.SnapshotID || !update.All || update.AutoProof != g.AutoProof || !bytes.Equal(update.Snapshot, approval.Snapshot) {
		t.Fatal("incorrect tablet refresh input")
	}

	// Chunk uploads are immutable, scoped to the connection and separate
	// from the vault's ordinary object API.
	blob := []byte(randomID())
	id := tokenHash(string(blob))
	path := route + "/" + g.Connection + "/" + id
	request("PUT", path, reader, blob, 401)
	request("PUT", path, writer, bytes.Repeat([]byte{1}, maxMCPChunk+1), 413)
	request("PUT", path, writer, blob[1:], 400)
	request("PUT", route+"/"+randomID()+"/"+id, writer, blob, 409)
	request("PUT", path, writer, blob, 204)
	request("PUT", path, writer, blob, 204)
	value, ok := m.progress.Load(vault)
	if progress, valid := value.(mcpProgress); !ok || !valid || progress.Chunks != 1 || progress.Bytes != int64(len(blob)) || progress.UpdatedMS <= 0 {
		t.Fatal("invalid progress or duplicate chunk counted twice")
	}
	request("GET", path, writer, nil, 405)
	request("GET", "/v2/vaults/"+vault+"/objects/"+id, reader, nil, 404)
	read, err := m.readMCPChunk(vault, g.Connection, id)
	check(err)
	if !bytes.Equal(read, blob) {
		t.Fatal("chunk differs")
	}
	check(m.beginChunkInventory(vault, &update))
	if err := m.putMCPChunk(vault, g.Connection, id, httptest.NewRequest("PUT", path, bytes.NewReader(blob))); err != errConflict {
		t.Fatal("concurrent upload crossed an active inventory")
	}
	m.refreshing.Delete(vault)
	missing := func(connection string) {
		t.Helper()
		if _, err := os.Stat(m.mcpChunkDir(vault, connection)); !os.IsNotExist(err) {
			t.Fatal("retained connection chunks")
		}
	}
	old := randomID()
	oldID := tokenHash(old)
	request("PUT", route+"/"+g.Connection+"/"+oldID, writer, []byte(old), 204)
	update.Snapshot = seal(true)
	update.AutoProof = randomID()
	for _, mutate := range []func(*wire.MCPRefresh){
		func(r *wire.MCPRefresh) { r.Connection = randomID() },
		func(r *wire.MCPRefresh) { r.Mode = "organize" },
		func(r *wire.MCPRefresh) { r.Expires = 0 },
		func(r *wire.MCPRefresh) { r.SnapshotID = randomID() },
		func(r *wire.MCPRefresh) { r.All = false },
		func(r *wire.MCPRefresh) { r.InkGeneration = randomID() },
		func(r *wire.MCPRefresh) { r.Keep = []string{randomID()} },
	} {
		stale := update
		mutate(&stale)
		request("PUT", route, writer, encode(stale), 409)
	}
	update.Keep = []string{id, id}
	request("PUT", route, writer, encode(update), 400)
	update.Keep = []string{id}
	head = commit(head)
	request("PUT", route, writer, encode(update), 409)
	_, err = m.readMCPChunk(vault, g.Connection, oldID)
	check(err)
	update.Head = head.ID()
	update.Snapshot = seal(true)
	// Token rotation during tablet work keeps the newer OAuth state.
	g.AccessHash, g.RefreshHash = randomID(), randomID()
	check(m.saveGrant(vault, &g, nil))
	wait = make(chan struct{})
	store.proposalWake.Store(vault, wait)
	request("PUT", route, writer, encode(update), 204)
	if _, ok = m.progress.Load(vault); ok {
		t.Fatal("finished refresh retained in-flight progress")
	}
	request("GET", route, writer, nil, 204)
	request("PUT", route, writer, encode(update), 409)
	current, err := m.loadGrant(vault)
	check(err)
	if current.AutoProof != update.AutoProof || current.AutoHead != head.ID() || current.AccessHash != g.AccessHash || current.RefreshHash != g.RefreshHash || cursor() != first {
		t.Fatal("tablet refresh lost a rotated token or changed the watch cursor")
	}
	select {
	case <-wait:
		t.Fatal("tablet update woke itself")
	default:
	}
	_, err = m.readMCPChunk(vault, g.Connection, id)
	check(err)
	if _, err = m.readMCPChunk(vault, g.Connection, oldID); !os.IsNotExist(err) {
		t.Fatal("unused chunk survived publication")
	}

	// Handwriting PUTs do not advance the signed tablet head or invalidate a
	// desktop scan's cursor, but they must change the All refresh generation.
	loadInkCursor := func() string {
		var inventory struct {
			Cursor string `json:"cursor"`
		}
		check(json.Unmarshal(request("GET", inkURL, reader, nil, 200), &inventory))
		return inventory.Cursor
	}
	inkCursor = loadInkCursor()
	slot := inkURL + "/" + randomID()
	packet := bytes.Repeat([]byte{1}, minInkRecord)
	request("PUT", slot, reader, packet, 204)
	select {
	case <-wait:
	default:
		t.Fatal("new handwriting did not wake the tablet")
	}
	writing := get()
	writing.Keep = []string{id}
	inkWatch := cursor()
	if writing.Head != head.ID() || writing.InkGeneration == update.InkGeneration || inkWatch == first || loadInkCursor() != inkCursor {
		t.Fatal("ink-only refresh changed the wrong cursor")
	}
	wait = make(chan struct{})
	store.proposalWake.Store(vault, wait)
	request("PUT", slot, reader, packet, 204)
	select {
	case <-wait:
		t.Fatal("idempotent OCR write woke the tablet")
	default:
	}
	packet[0]++
	request("PUT", slot, reader, packet, 204)
	request("PUT", route, writer, encode(writing), 409)
	writing = get()
	writing.Keep = []string{id}
	request("PUT", route, writer, encode(writing), 204)
	request("GET", route, writer, nil, 204)
	inkWatch = cursor()
	wait = make(chan struct{})
	store.proposalWake.Store(vault, wait)
	request("DELETE", inkURL, reader, nil, 204)
	select {
	case <-wait:
	default:
		t.Fatal("clearing handwriting did not wake the tablet")
	}
	cleared := get()
	if cleared.Head != head.ID() || cursor() == inkWatch || !wire.ValidID(cleared.InkReset) || cleared.InkReset == writing.InkReset {
		t.Fatal("clear did not invalidate prior OCR")
	}
	store.ink.Delete(vault) // Simulate a cold process loading the durable marker.
	cold := get()
	if cold.InkReset != cleared.InkReset || cold.InkGeneration != cleared.InkGeneration {
		t.Fatal("handwriting reset was not durable")
	}
	cleared.Keep = []string{id}
	request("PUT", route, writer, encode(cleared), 204)
	request("GET", route, writer, nil, 204)
	// A pre-OCR tablet does not echo either field. Its ordinary file
	// refresh must still commit exactly once.
	head = commit(head)
	legacy := get()
	legacy.InkGeneration, legacy.InkReset = "", ""
	legacy.Keep = []string{id}
	request("PUT", route, writer, encode(legacy), 204)
	request("GET", route, writer, nil, 204)
	wait = make(chan struct{})
	store.proposalWake.Store(vault, wait)

	manual := map[string]any{"connection": g.Connection, "snapshot": seal(true), "all": true}
	request("PUT", browser, reader, encode(manual), 400)
	manual["autoProof"] = randomID()
	beforeManual := cursor()
	request("PUT", browser, reader, encode(manual), 204)
	retry := get()
	if cursor() == beforeManual || retry.AutoProof != legacy.AutoProof || !bytes.Equal(retry.Snapshot, legacy.Snapshot) {
		t.Fatal("same-head refresh must wake the tablet and preserve its last verified share")
	}
	select {
	case <-wait:
	default:
		t.Fatal("manual share update did not wake tablet")
	}
	stale := get()
	request("PUT", browser, reader, encode(map[string]any{"connection": g.Connection, "snapshot": seal(false)}), 204)
	request("GET", route, writer, nil, 204)
	request("PUT", route, writer, encode(stale), 409)
	request("PUT", path, writer, blob, 409)
	missing(g.Connection)
	if cursor() != empty {
		t.Fatal("opt-out retained automatic cursor")
	}

	// An opted-in selection can refresh without giving access to files.
	request("PUT", browser, reader, encode(map[string]any{"connection": g.Connection, "snapshot": seal(false), "autoProof": randomID()}), 204)
	selection := get()
	if selection.All {
		t.Fatal("selection expanded to all files")
	}
	request("PUT", path, writer, blob, 409)
	selection.Snapshot, selection.AutoProof = seal(false), randomID()
	request("PUT", route, writer, encode(selection), 204)
	request("GET", route, writer, nil, 204)
	beforeInk := cursor()
	inkCursor = loadInkCursor()
	request("PUT", slot, reader, packet, 204)
	if cursor() != beforeInk {
		t.Fatal("handwriting changed a selection-only watch")
	}
	request("GET", route, writer, nil, 204)

	request("PUT", browser, reader, encode(manual), 204)
	request("PUT", path, writer, blob, 204)
	previous := g.Connection
	g.Connection = randomID()
	approval.Connection = g.Connection
	g.AutoHead = ""
	check(m.saveGrant(vault, &g, seal(true)))
	missing(previous)
	request("PUT", path, writer, blob, 409)
	request("PUT", route+"/"+g.Connection+"/"+id, writer, blob, 204)
	g.RefreshUntil = time.Now().Add(-time.Minute)
	check(m.saveGrant(vault, &g, nil))
	request("GET", route, writer, nil, 204)
	missing(g.Connection)
}
