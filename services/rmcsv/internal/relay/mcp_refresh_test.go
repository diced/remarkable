//go:build linux || darwin

package relay

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
	projection := 0
	request := func(method, path, token string, body []byte, want int) []byte {
		t.Helper()
		r := httptest.NewRequest(method, m.origin+path, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		if projection != 0 && path == route {
			r.Header.Set(wire.MCPProjectionHeader, strconv.Itoa(projection))
		}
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
	status := func(ready, pending bool) {
		t.Helper()
		var settings struct{ All, CanRecheck, InventoryPending bool }
		check(json.Unmarshal(request("GET", browser, reader, nil, 200), &settings))
		if !settings.All || settings.CanRecheck != ready || settings.InventoryPending != pending {
			t.Fatalf("unexpected recheck status: %+v", settings)
		}
	}
	status(false, false)
	recheck := encode(map[string]any{"connection": g.Connection, "recheck": true})
	request("PUT", browser, reader, recheck, 409)
	get := func() wire.MCPRefresh {
		t.Helper()
		var r wire.MCPRefresh
		raw := request("GET", route, writer, nil, 200)
		check(decodeRecordBytes(raw, &r))
		if r.Projection != projection || projection == 0 && bytes.Contains(raw, []byte(`"projection"`)) {
			t.Fatal("projection echo did not match the tablet's advertised version")
		}
		r.Projection = 0
		return r
	}
	projection = wire.MCPProjectionVersion + 1
	if bytes.Contains(request("GET", route, writer, nil, 200), []byte(`"projection"`)) {
		t.Fatal("echoed an unsupported projection version")
	}
	projection = 0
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
	read, err := m.readMCPChunk(vault, g.Connection, id, nil)
	check(err)
	if !bytes.Equal(read, blob) {
		t.Fatal("chunk differs")
	}
	verify, err := m.beginChunkInventory(vault, &update)
	check(err)
	if verify {
		t.Fatal("first publication should not reread newly uploaded ciphertext")
	}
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
	_, err = m.readMCPChunk(vault, g.Connection, oldID, nil)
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
	_, err = m.readMCPChunk(vault, g.Connection, id, nil)
	check(err)
	if _, err = m.readMCPChunk(vault, g.Connection, oldID, nil); !os.IsNotExist(err) {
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

	// The previous writer marked this revision current without v1's live
	// scene projection. Upgrading only the tablet must repair it once.
	status(true, true)
	projection = wire.MCPProjectionVersion
	upgraded := get()
	if !upgraded.Rebuild || upgraded.Head != head.ID() || upgraded.AutoProof != legacy.AutoProof {
		t.Fatal("an already-current old share did not trigger a projection rebuild")
	}
	upgraded.Keep, upgraded.Rebuild = []string{id}, false
	request("PUT", route, writer, encode(upgraded), 204)
	request("GET", route, writer, nil, 204)
	ready, err := m.loadGrant(vault)
	check(err)
	if ready.AutoProjection != projection || ready.AutoInk != m.inkGeneration(vault) {
		t.Fatal("publication did not preserve the status generation")
	}
	inkCursor = loadInkCursor()
	request("PUT", slot, reader, packet, 204)
	ocr := get()
	if ocr.Rebuild {
		t.Fatal("an OCR-only upload should not reread every document")
	}
	ocr.Keep = []string{id}
	wait = make(chan struct{})
	store.proposalWake.Store(vault, wait)

	manual := map[string]any{"connection": g.Connection, "snapshot": seal(true), "all": true}
	request("PUT", browser, reader, encode(manual), 400)
	manual["autoProof"] = randomID()
	status(true, false)
	request("PUT", browser, reader, encode(map[string]any{"connection": randomID(), "recheck": true}), 409)
	manual["recheck"] = true
	request("PUT", browser, reader, encode(manual), 400)
	delete(manual, "recheck")
	beforeManual := cursor()
	request("PUT", browser, reader, recheck, 204)
	status(true, true)
	retry := get()
	if !retry.Rebuild || cursor() == beforeManual || retry.AutoProof != legacy.AutoProof || !bytes.Equal(retry.Snapshot, legacy.Snapshot) {
		t.Fatal("same-head refresh must wake the tablet and preserve its last verified share")
	}
	// In-flight OCR must not consume an explicit rebuild request, even
	// though the browser retained exactly the same approved ciphertext.
	request("PUT", route, writer, encode(ocr), 409)
	retry.Keep, retry.Rebuild = []string{id}, false
	request("PUT", browser, reader, encode(manual), 204)
	request("PUT", route, writer, encode(retry), 409)
	retry = get()
	retry.Keep, retry.Rebuild = []string{id}, false
	// A partial inventory cannot be published, clear the current share,
	// or prune any files. Only the writer's list positions are returned.
	lost, spare := randomID(), randomID()
	lostID, spareID := tokenHash(lost), tokenHash(spare)
	request("PUT", route+"/"+g.Connection+"/"+spareID, writer, []byte(spare), 204)
	// A manual refresh also discovers a checksum failure in a file which
	// still exists at the expected length. It cannot be pruned yet.
	damagedID := tokenHash(string(blob) + "staged")
	request("PUT", route+"/"+g.Connection+"/"+damagedID, writer, []byte(string(blob)+"staged"), 204)
	damagedPath := filepath.Join(m.mcpChunkDir(vault, g.Connection), damagedID)
	check(os.WriteFile(damagedPath, []byte(string(blob)+"broken"), 0600))
	retry.Keep = append(retry.Keep, lostID, damagedID)
	invalidRepair := retry
	invalidRepair.InkGeneration = randomID()
	request("PUT", route, writer, encode(invalidRepair), 409)
	var repair wire.MCPRepair
	check(decodeRecordBytes(request("PUT", route, writer, encode(retry), 200), &repair))
	if !slices.Equal(repair.Missing, []int{1, 2}) || get().SnapshotID != retry.SnapshotID {
		t.Fatal("missing chunk response changed the share or exposed the wrong references")
	}
	_, err = os.Stat(damagedPath)
	check(err)
	_, err = m.readMCPChunk(vault, g.Connection, spareID, nil)
	check(err)
	retry.Keep = retry.Keep[:2]
	request("PUT", route+"/"+g.Connection+"/"+lostID, writer, []byte(lost), 204)
	request("PUT", route, writer, encode(retry), 204)
	if _, err = m.readMCPChunk(vault, g.Connection, spareID, nil); !os.IsNotExist(err) {
		t.Fatal("repair left unrelated files after final publication")
	}
	if _, err := os.Stat(damagedPath); !os.IsNotExist(err) {
		t.Fatal("retained damaged file after successful publication")
	}
	request("GET", route, writer, nil, 204)
	request("PUT", browser, reader, encode(manual), 204)
	select {
	case <-wait:
	default:
		t.Fatal("manual share update did not wake tablet")
	}
	stale := get()
	request("PUT", browser, reader, encode(map[string]any{"connection": g.Connection, "snapshot": seal(false)}), 204)
	// A stale browser requesting a recheck must never restore broader access.
	request("PUT", browser, reader, recheck, 409)
	request("GET", route, writer, nil, 204)
	request("PUT", route, writer, encode(stale), 409)
	request("PUT", path, writer, blob, 409)
	missing(g.Connection)
	if cursor() != empty {
		t.Fatal("opt-out retained automatic cursor")
	}

	// An opted-in selection can refresh without giving access to files.
	request("PUT", browser, reader, encode(map[string]any{"connection": g.Connection, "snapshot": seal(false), "autoProof": randomID()}), 204)
	request("PUT", browser, reader, recheck, 409)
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
	packet[0]++
	request("PUT", slot, reader, packet, 204)
	if cursor() != beforeInk {
		t.Fatal("handwriting changed a selection-only watch")
	}
	request("GET", route, writer, nil, 204)

	request("PUT", browser, reader, encode(manual), 204)
	// A whole missing derivative directory has the same bounded response.
	absent := get()
	absent.Keep = []string{id, lostID}
	check(decodeRecordBytes(request("PUT", route, writer, encode(absent), 200), &repair))
	if len(repair.Missing) != 2 || repair.Missing[0] != 0 || repair.Missing[1] != 1 {
		t.Fatal("incomplete repair inventory for absent chunk directory")
	}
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

func TestMCPRepairOnRead(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	store, err := Open(t.TempDir(), randomID())
	check(err)
	defer store.Close()
	m := &mcpService{store: store, origin: "https://notes.example"}
	pub, key, err := ed25519.GenerateKey(nil)
	check(err)
	vault := hex.EncodeToString(pub)
	check(store.register(vault, credentials{ReadHash: randomID(), WriteHash: randomID()}))
	check(store.putObject(vault, tokenHash("manifest"), strings.NewReader("manifest")))
	head := wire.Head{Vault: vault, Sequence: 1, Manifest: tokenHash("manifest")}
	raw, err := head.SigningBytes()
	check(err)
	head.Signature = ed25519.Sign(key, raw)
	check(store.commit(vault, head))

	g := mcpGrant{
		Resource: m.resource(), Recipient: randomID(), Mode: "catalog", All: true,
		Connection: randomID(), AccessHash: randomID(), AccessUntil: time.Now().Add(time.Hour),
		AutoHead: head.ID(), AutoInk: m.inkGeneration(vault), AutoSelection: randomID(),
		AutoProjection: wire.MCPProjectionVersion, AutoProof: randomID(), capability: bytes.Repeat([]byte{7}, 32),
	}
	const doc = "10000000-0000-4000-8000-000000000001"
	body := bytes.Repeat([]byte{1}, (1<<20)+20)
	file := wire.MCPFile{Path: doc + ".pdf", Size: int64(len(body)), Hash: tokenHash(string(body))}
	box, aad, err := wire.MCPFileBox(vault, g.Connection, g.capability, file.Hash)
	check(err)
	first := box.Seal(nil, nil, body[:1<<20], aad)
	last := box.Seal(nil, nil, body[1<<20:], aad)
	file.Chunks = []string{tokenHash(string(first)), tokenHash(string(last))}
	snapshot := &chatSnapshot{
		All: true, Ready: true, Base: base64.StdEncoding.EncodeToString(head.Signature), Created: 1,
		Documents: []chatDocument{{ID: doc, Title: "Notes", Kind: "pdf", Files: []wire.MCPFile{file}}},
	}
	encrypted, err := snapshot.Seal(vault, g.Connection, g.capability)
	check(err)
	check(m.saveGrant(vault, &g, encrypted))
	upload := func(data []byte) {
		t.Helper()
		check(m.putMCPChunk(vault, g.Connection, tokenHash(string(data)), httptest.NewRequest("PUT", "/", bytes.NewReader(data))))
	}
	upload(first)
	upload(last)
	view := &sharedView{chatSnapshot: snapshot, grant: g, vault: vault}
	id := file.Chunks[1]
	name := filepath.Join(m.mcpChunkDir(vault, g.Connection), id)
	last[0] ^= 1
	check(os.WriteFile(name, last, 0600))
	// Ordinary incremental updates enumerate addresses without reading
	// file bytes. The verified read below triggers the stronger check.
	_, missing, err := m.unusedMCPChunks(t.Context(), vault, g.Connection, file.Chunks, false)
	check(err)
	if len(missing) != 0 {
		t.Fatal("ordinary inventory reread unchanged file contents")
	}
	wait := make(chan struct{})
	store.proposalWake.Store(vault, wait)
	stale := *view
	stale.grant.SnapshotID = randomID()
	buf := make([]byte, maxMCPChunk+1)
	_, _ = m.readPublishedMCPChunk(&stale, id, buf)
	stale.grant = g
	stale.grant.AccessHash = randomID()
	_, _ = m.readPublishedMCPChunk(&stale, id, buf)
	_, _ = m.readPublishedMCPChunk(view, randomID(), buf)
	_, _ = m.readPublishedMCPChunk(view, "../private", buf)
	_, err = m.readPublishedMCPChunk(view, file.Chunks[0], buf)
	check(err)
	select {
	case <-wait:
		t.Fatal("a healthy read, stale grant, or foreign address started a repair")
	default:
	}
	if _, err := m.readPublishedMCPChunk(view, id, buf); !errors.Is(err, errDamaged) {
		t.Fatal("corruption was not reported")
	}
	select {
	case <-wait:
	default:
		t.Fatal("confirmed corruption did not wake the tablet")
	}
	queued, err := m.loadGrant(vault)
	check(err)
	if queued.AutoInk != "" || queued.AutoSelection == g.AutoSelection || queued.SnapshotID != g.SnapshotID ||
		queued.AutoProof != g.AutoProof || queued.AutoHead != g.AutoHead {
		t.Fatal("repair changed the active grant or skipped invalidation")
	}
	_, _ = m.readPublishedMCPChunk(view, id, buf)
	again, err := m.loadGrant(vault)
	check(err)
	if again.AutoSelection != queued.AutoSelection {
		t.Fatal("duplicate read failure triggered more than one repair")
	}
	refresh := func(update *wire.MCPRefresh) any {
		t.Helper()
		reply, err := m.refreshSnapshot(t.Context(), vault, update, wire.MCPProjectionVersion)
		check(err)
		return reply
	}
	update := refresh(nil).(*wire.MCPRefresh)
	update.Keep = file.Chunks
	repair := refresh(update).(wire.MCPRepair)
	if !slices.Equal(repair.Missing, []int{1}) {
		t.Fatalf("unexpected repair indices %v", repair.Missing)
	}
	last = box.Seal(nil, nil, body[1<<20:], aad)
	upload(last)
	file.Chunks = []string{file.Chunks[0], tokenHash(string(last))}
	next := *snapshot
	next.Documents = slices.Clone(snapshot.Documents)
	next.Documents[0].Files = []wire.MCPFile{file}
	update.Snapshot, err = next.Seal(vault, g.Connection, g.capability)
	check(err)
	update.AutoProof, update.Keep = randomID(), file.Chunks
	if refresh(update) != nil || refresh(nil) != nil {
		t.Fatal("completed repair did not settle")
	}
	repaired, err := m.loadGrant(vault)
	check(err)
	repaired.capability = g.capability
	view = &sharedView{chatSnapshot: &next, grant: repaired, vault: vault}
	var restored bytes.Buffer
	check(m.writeSharedFile(t.Context(), view, file, &restored))
	if !bytes.Equal(restored.Bytes(), body) {
		t.Fatal("repaired derivative differs from source")
	}
	latest, err := store.latest(vault)
	check(err)
	if latest.ID() != head.ID() {
		t.Fatal("repair advanced the private backup revision")
	}
	check(os.Remove(filepath.Join(m.mcpChunkDir(vault, g.Connection), file.Chunks[0])))
	if _, err = m.readPublishedMCPChunk(view, file.Chunks[0], buf); !os.IsNotExist(err) {
		t.Fatal("missing encrypted derivative should not be readable")
	}
	if r, ok := refresh(nil).(*wire.MCPRefresh); !ok || !r.Rebuild {
		t.Fatal("missing approved derivative did not request repair")
	}
}
