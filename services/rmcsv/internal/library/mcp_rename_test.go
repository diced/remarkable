//go:build linux || darwin

package library

import (
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"rmcsv/internal/wire"
)

func TestMCPRenameRechecksCatalog(t *testing.T) {
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const (
		normal    = "10000000-0000-4000-8000-000000000001"
		corrected = "20000000-0000-4000-8000-000000000002"
		untagged  = "30000000-0000-4000-8000-000000000003"
		changed   = "40000000-0000-4000-8000-000000000004"
		hidden    = "50000000-0000-4000-8000-000000000005"
		folder    = "60000000-0000-4000-8000-000000000006"
	)
	files := map[string]string{folder + ".metadata": `{"type":"CollectionType","visibleName":"Folder"}`}
	for _, id := range []string{normal, corrected, untagged, changed, hidden} {
		files[id+".metadata"] = `{"type":"DocumentType","visibleName":"Before"}`
		files[id+".content"] = `{"pages":["page"]}`
		files[id+"/page.rm"] = "ink"
	}
	files[hidden+".metadata"] = fmt.Sprintf(`{"type":"DocumentType","visibleName":"Child","parent":"%s"}`, folder)
	files[corrected+".content"] = `{"cPages":{"pages":[{"id":"removed","deleted":"1"},{"id":"page"}]}}`
	files[corrected+"/removed.rm"] = "retired ink"
	o, state, transport := nativeSignedFixture(t, files)
	share := wire.MCPSnapshot{All: true, Created: 42, Base: base64.StdEncoding.EncodeToString(o.Checkpoint.Signature), Documents: []wire.MCPDocument{}}
	check(refreshMCPCatalog(ctx, o, &share, nil))
	// The corrected book has an expected version even before its first
	// OCR upload. An ordinary unindexed book has no such proof.
	for i := range share.Documents {
		d := &share.Documents[i]
		for j := range d.Files {
			d.Files[j].Chunks = []string{strings.Repeat("f", 64)}
		}
		switch d.ID {
		case normal:
			d.Files = append(d.Files, wire.MCPFile{Path: normal + ".ocr", Hash: digest([]byte("ocr")), Size: 3, Chunks: []string{strings.Repeat("e", 64)}})
		case untagged:
			d.OCRVersion = ""
		}
	}
	request := wire.MCPRefresh{All: true, Connection: strings.Repeat("c", 64), Mode: "catalog"}
	key, err := mcpKey(o, &request, "")
	check(err)
	sealed, err := share.Seal(o.Vault, request.Connection, key)
	check(err)
	open := func() *wire.MCPSnapshot {
		s, err := wire.OpenMCPSnapshot(o.Vault, request.Connection, key, sealed)
		check(err)
		return s
	}

	draft, err := NativeDraft(ctx, o)
	check(err)
	for name, text := range map[string]string{
		normal + ".metadata": `{"type":"DocumentType","visibleName":"After","pinned":true}`,
		folder + ".metadata": `{"type":"CollectionType","visibleName":"Folder","parent":"trash"}`,
		// Not a render input, but still part of the signed package.
		changed + "/extra.json": "extra",
	} {
		ref, err := StoreNativeObject(ctx, o, strings.NewReader(text))
		check(err)
		draft.Files[name] = ref
	}
	check(PublishNative(ctx, o, state, draft.Files, func(string) bool { return true }, nil))
	descriptors := make(map[string]string)
	for name, ref := range draft.Files {
		if id, ok := strings.CutSuffix(name, ".content"); ok {
			descriptors[ref.Chunks[0]] = id
		}
	}
	reads := make(map[string]int)
	store := transport.store
	transport.store = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for id := range strings.SplitSeq(r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:], ",") {
			if doc := descriptors[id]; doc != "" {
				reads[doc]++
			}
		}
		store.ServeHTTP(w, r)
	})
	next := open()
	check(refreshMCPCatalog(ctx, o, next, nil))
	if !maps.Equal(reads, map[string]int{untagged: 1, changed: 1}) {
		t.Fatalf("unexpected descriptor reads %v", reads)
	}
	if len(next.Documents) != 4 || next.Documents[0].Title != "After" || !next.Documents[0].Pinned ||
		next.Documents[3].OCRVersion == share.Documents[3].OCRVersion {
		t.Fatal("lost rename, inherited Trash, or package change")
	}
	for i, d := range next.Documents[:2] {
		if d.PageCount != 1 || len(d.Files) != 2 || d.CorrectedInkOrder != (d.ID == corrected) ||
			d.OCRVersion == "" || d.OCRVersion != share.Documents[i].OCRVersion {
			t.Fatal("lost live page filter or handwriting order")
		}
		for _, f := range d.Files {
			if !slices.Equal(f.Chunks, draft.Files[f.Path].Chunks) {
				t.Fatal("reused derivative addresses or stale handwriting")
			}
		}
	}
	bad := open()
	bad.Documents[0].Files[0].Size++
	if err := refreshMCPCatalog(ctx, o, bad, nil); !errors.Is(err, errFileChecksum) {
		t.Fatalf("mismatched file passed the package check: %v", err)
	}
	clear(reads)
	request.Rebuild = true
	check(prepareMCPRefresh(ctx, o, &request, key, open(), nil, nil))
	if !maps.Equal(reads, map[string]int{normal: 1, corrected: 1, untagged: 1, changed: 1}) {
		t.Fatalf("explicit recheck skipped live descriptors %v", reads)
	}
}
