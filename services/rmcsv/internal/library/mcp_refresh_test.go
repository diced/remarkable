package library

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"rmcsv/internal/relay"
	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

func TestReaderAutoProof(t *testing.T) {
	o := &vault.Owner{Access: vault.Access{Key: make([]byte, 32), Vault: strings.Repeat("ab", 32)}}
	for i := range o.Key {
		o.Key[i] = byte(i)
	}
	r := wire.MCPRefresh{Connection: strings.Repeat("cd", 32), Mode: "catalog", Snapshot: make([]byte, 64)}
	for i := range r.Snapshot {
		r.Snapshot[i] = 255 - byte(i)
	}
	const want = "35d7d3c5e64109b3289991f8329fa04a6c7e7c02d41219b4429e3d38fc92210e"
	if got, err := mcpAutoProof(o, &r); err != nil || got != want {
		t.Fatal("reader and writer disagree about consent")
	}
	r.Mode = "organize"
	if got, err := mcpAutoProof(o, &r); err != nil || got == want {
		t.Fatal("permission change didn't invalidate consent")
	}
	r.Expires = 1
	if _, err := mcpAutoProof(o, &r); err == nil {
		t.Fatal("expired permission")
	}
}

func TestMCPRebuildSignedProjection(t *testing.T) {
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	token := strings.Repeat("b", 32)
	store, err := relay.Open(t.TempDir(), token)
	check(err)
	defer store.Close()
	var mu sync.Mutex
	var offered, published wire.MCPRefresh
	var attempts, uploads int
	var keepAsking bool
	chunks := map[string][]byte{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, suffix, ok := strings.Cut(r.URL.Path, "/chatgpt")
		if !ok {
			store.ServeHTTP(w, r)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if suffix == "" && r.Header.Get(wire.MCPProjectionHeader) != strconv.Itoa(wire.MCPProjectionVersion) {
			http.Error(w, "missing projection version", 400)
			return
		}
		switch {
		case r.Method == "GET" && suffix == "":
			_ = json.NewEncoder(w).Encode(offered)
			return
		case r.Method == "PUT" && suffix == "":
			attempts++
			var update wire.MCPRefresh
			if json.NewDecoder(r.Body).Decode(&update) != nil || update.Projection != 0 || update.Rebuild {
				http.Error(w, "invalid snapshot", 400)
				return
			}
			for i, id := range update.Keep {
				if chunks[id] == nil || keepAsking {
					_ = json.NewEncoder(w).Encode(wire.MCPRepair{Missing: []int{i}})
					return
				}
			}
			published = update
		case r.Method == "PUT" && strings.HasPrefix(suffix, "/"+offered.Connection+"/"):
			data, err := io.ReadAll(r.Body)
			if err != nil || digest(data) != filepath.Base(suffix) {
				http.Error(w, "invalid chunk", 400)
				return
			}
			chunks[digest(data)] = data
			uploads++
		default:
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(204)
	}))
	defer server.Close()
	o, err := vault.NewOwner(server.URL)
	check(err)
	check(Register(ctx, o, token))
	state, source := filepath.Join(t.TempDir(), "owner"), t.TempDir()
	check(vault.Create(state, o))
	const (
		modern = "10000000-0000-4000-8000-000000000001"
		legacy = "20000000-0000-4000-8000-000000000002"
		broken = "30000000-0000-4000-8000-000000000003"
		orphan = "40000000-0000-4000-8000-000000000004"
	)
	want := map[string]string{
		modern + ".content": `{"pages":{},"redirectionPageMap":{},"cPages":{"pages":[
			{"id":"p","idx":{"value":"b"},"template":{"value":" Paper:l "}},
			{"id":"a","idx":"a","redir":0},
			{"id":"removed","deleted":{"value":"1"},"template":"Retired"}]}}`,
		modern + ".pdf":                      "%PDF-1.4\n" + strings.Repeat("x", chunkSize) + "\n%%EOF",
		modern + "/p.rm":                     "new ink",
		modern + "/p/figures/art.webp":       "drawing",
		modern + "/nested/a.rm":              "PDF annotation",
		modern + "/templates/Paper.template": "custom page model",
		legacy + ".content":                  `{"pages":["leaf",0]}`,
		legacy + ".pagedata":                 "\ufeff Lined:p \r\nBlank\r\nRetired\r\n",
		legacy + "/leaf.rm":                  "legacy ink",
		legacy + "/0.rm":                     "legacy numeric ink",
		legacy + "/0/assets/figure.jpg":      "live numeric image",
		legacy + "/shared/figure.jpg":        "shared image",
		legacy + "/Lined.template":           "custom ruled paper",
		broken + ".content":                  `{"cPages":{"pages":{}},"pages":["wrong"]}`,
	}
	write := func(path, body string) {
		t.Helper()
		name := filepath.Join(source, path)
		check(os.MkdirAll(filepath.Dir(name), 0700))
		check(os.WriteFile(name, []byte(body), 0600))
	}
	for _, doc := range []string{modern, legacy, broken} {
		write(doc+".metadata", `{"visibleName":"Notes","type":"DocumentType"}`)
	}
	for path, data := range want {
		write(path, data)
	}
	for _, name := range []string{
		modern + "/removed.rm", modern + "/removed/a.png", modern + "/ignored.RM",
		modern + "/" + orphan + "/photo.jpg", modern + "/templates/Retired.template",
		modern + "/p/.cache/private.jpg", modern + ".thumbnails/p.png",
		legacy + "/Retired.template", broken + "/wrong.rm", broken + "/wrong/hidden.png",
		legacy + "/1/assets/figure.jpg", legacy + "/0001/forgotten.png", legacy + "/-2/forgotten.jpg",
		legacy + "/9223372036854775808/forgotten.webp",
	} {
		write(name, "must not be shared")
	}
	check(Publish(ctx, o, state, source))
	// Simulate an older ready share at the very same revision with missing
	// files and catalog items. An explicit rebuild must not take its fast path.
	stale := wire.MCPSnapshot{
		Base: base64.StdEncoding.EncodeToString(o.Checkpoint.Signature), Created: 42, All: true, Ready: true,
		Documents: []wire.MCPDocument{{ID: modern, Title: "Old", Kind: "pdf"}},
	}
	input := wire.MCPRefresh{
		Projection: wire.MCPProjectionVersion, Rebuild: true, All: true, Mode: "catalog", Head: o.Checkpoint.ID(),
		Connection: strings.Repeat("c", 64), SnapshotID: strings.Repeat("d", 64),
	}
	key, err := mcpKey(o, &input, "")
	check(err)
	input.Snapshot, err = stale.Seal(o.Vault, input.Connection, key)
	check(err)
	input.AutoProof, err = mcpAutoProof(o, &input)
	check(err)
	mu.Lock()
	offered = input
	mu.Unlock()
	check(RefreshMCP(ctx, o, nil))
	mu.Lock()
	initial, err := wire.OpenMCPSnapshot(o.Vault, input.Connection, key, published.Snapshot)
	check(err)
	var lost, unchanged string
	for _, file := range initial.Documents[0].Files {
		if file.Path == modern+".pdf" && len(file.Chunks) == 2 {
			lost, unchanged = file.Chunks[1], file.Chunks[0]
		}
	}
	if lost == "" || chunks[lost] == nil || attempts != 1 || len(chunks) != len(want)+1 {
		t.Fatal("expected complete two-chunk PDF in the initial projection")
	}
	delete(chunks, lost)
	offered = published
	offered.Keep = nil
	// A legacy relay wakes a new tablet for handwriting without echoing a
	// projection. The prior ready catalog lacks the corrected-order tag.
	// The string tombstone above requires that tag even at the same head.
	offered.InkGeneration = strings.Repeat("e", 64)
	before := uploads
	mu.Unlock()
	// The signed source is unchanged. The first PUT discovers the loss,
	// the second must use a new sealed address for just that chunk.
	check(RefreshMCP(ctx, o, nil))
	mu.Lock()
	if attempts != 3 || uploads != before+1 || slices.Contains(published.Keep, lost) || !slices.Contains(published.Keep, unchanged) {
		t.Fatal("repair did not preserve the rest of the derivative")
	}
	upgraded, err := wire.OpenMCPSnapshot(o.Vault, input.Connection, key, published.Snapshot)
	check(err)
	if initial.Documents[0].OCRVersion != "" || !wire.ValidID(upgraded.Documents[0].OCRVersion) {
		t.Fatal("legacy same-head refresh missed the corrected page order")
	}
	offered = published
	offered.Projection = wire.MCPProjectionVersion
	offered.Keep = nil
	keepAsking = true
	mu.Unlock()
	if RefreshMCP(ctx, o, nil) == nil {
		t.Fatal("a second repair request should abort publication")
	}
	mu.Lock()
	defer mu.Unlock()
	if attempts != 5 || uploads != before+2 {
		t.Fatal("repair retry was not bounded")
	}
	proof, err := mcpAutoProof(o, &published)
	check(err)
	if published.AutoProof != proof || published.Rebuild || published.Head != input.Head {
		t.Fatal("invalid rebuilt snapshot proof or revision")
	}
	share, err := wire.OpenMCPSnapshot(o.Vault, input.Connection, key, published.Snapshot)
	check(err)
	if !share.All || !share.Ready || len(share.Documents) != 3 || share.Documents[0].Title != "Notes" ||
		share.Documents[0].PageCount != 2 || share.Documents[1].PageCount != 2 || share.Documents[2].PageCount != 0 {
		t.Fatal("incorrect live catalog")
	}
	for _, d := range share.Documents {
		for _, file := range d.Files {
			original, ok := want[file.Path]
			if !ok || file.Hash != digest([]byte(original)) {
				t.Fatalf("unexpected file %s", file.Path)
			}
			box, aad, err := wire.MCPFileBox(o.Vault, input.Connection, key, file.Hash)
			check(err)
			var plain []byte
			for _, id := range file.Chunks {
				plain, err = box.Open(plain, nil, chunks[id], aad)
				check(err)
			}
			if string(plain) != original {
				t.Fatalf("restored data differs for %s", file.Path)
			}
			delete(want, file.Path)
		}
	}
	if len(want) != 0 || before != len(published.Keep) {
		t.Fatalf("incomplete projected file plan, %d files missing", len(want))
	}
}

func TestMCPRepairChunks(t *testing.T) {
	keep := []string{"first", "second"}
	for _, raw := range []string{`{}`, `{"missing":[]}`, `{"missing":[2]}`, `{"missing":[-1]}`,
		`{"missing":[0,0]}`, `{"missing":["path"]}`, `{"missing":[0.5]}`, `{"missing":[null]}`,
		`{"missing":[0],"path":"other"}`, `{"missing":[0]}{}`} {
		if _, err := mcpRepairChunks([]byte(raw), keep); err == nil {
			t.Fatalf("accepted invalid repair request %s", raw)
		}
	}
	missing, err := mcpRepairChunks([]byte(`{"missing":[0,1]}`), keep)
	if err != nil || !missing["first"] || !missing["second"] {
		t.Fatal("repair indices were not resolved against the proposed derivative list")
	}
}
