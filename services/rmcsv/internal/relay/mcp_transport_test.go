package relay

import (
	"bytes"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
)

func TestMCPWorkerOutput(t *testing.T) {
	// Splitting every byte at a pipe boundary must not alter payloads.
	for _, tc := range []struct {
		action string
		reply  string
	}{
		{"render", "RM1 {\"count\":3,\"lengths\":[3,3],\"warnings\":[\"sample\"]}\nabcde\x00"},
		{"render", "{\"count\":3,\"images\":[\"YWJj\",\"ZGUA\"],\"warnings\":[\"sample\"]}"},
		{"pdf", "RM1 {\"count\":3,\"lengths\":[6],\"warnings\":[\"sample\"]}\nabcde\x00"},
		{"pdf", "{\"count\":3,\"pdf\":\"YWJjZGUA\",\"warnings\":[\"sample\"]}"},
	} {
		in := renderInput{Action: tc.action, Pages: []int{2, 3}, Binary: true}
		var out renderedPages
		if err := readRenderReply(iotest.OneByteReader(strings.NewReader(tc.reply)), in, &out); err != nil {
			t.Fatal(err)
		}
		if out.Count != 3 || len(out.Warnings) != 1 || out.Warnings[0] != "sample" {
			t.Fatal("missing worker metadata")
		}
		if tc.action == "pdf" && string(out.PDF) != "abcde\x00" {
			t.Error("wrong PDF payload")
		}
		if tc.action == "render" && (len(out.Images) != 2 || !bytes.Equal(out.Images[0], []byte("abc")) || string(out.Images[1]) != "de\x00") {
			t.Error("wrong image payloads")
		}
	}
}
func TestMCPWorkerRejectsInvalidFraming(t *testing.T) {
	for _, tc := range []struct {
		action string
		reply  string
	}{
		{"text", "RM1 {\"count\":2,\"lengths\":[1]}\nx"},
		{"pdf", "RM1 {\"count\":1,\"lengths\":[0]}\n"},
		{"pdf", "RM1 {\"count\":1,\"lengths\":[-1]}\n"},
		{"pdf", "RM1 {\"count\":1,\"lengths\":[67108865]}\nx"},
		{"pdf", "RM1 {\"count\":1,\"lengths\":[2]}\nx"},
		{"pdf", "RM1 {\"count\":1,\"lengths\":[1]}\nxy"},
		{"pdf", "RM1 {\"count\":1,\"lengths\":[1,1]}\nxy"},
		{"pdf", "RM1 " + strings.Repeat(" ", 16<<10) + "{\"count\":1,\"lengths\":[1]}\nx"},
		{"render", "RM1 {\"count\":1,\"lengths\":[1]}\nx"},
		{"render", "RM1 {\"count\":3,\"lengths\":[1048577,1]}\nx"},
		{"render", "RM1 {\"count\":3,\"lengths\":[1,1],\"reduced\":[true]}\nxy"},
		{"render", "RM1 {\"count\":3,\"lengths\":[1,1],\"pageWarnings\":[[]]}\nxy"},
		{"render", "RM1 {\"count\":3,\"lengths\":[1,1],\"pageWarnings\":[[],[0]]}\nxy"},
		{"render", "RM1 {\"count\":3,\"lengths\":[1,1],\"pageWarnings\":[[-1],[]]}\nxy"},
		{"pdf", "RM1 {\"count\":3,\"lengths\":[2],\"pageWarnings\":[[]]}\nxy"},
	} {
		var out renderedPages
		if err := readRenderReply(strings.NewReader(tc.reply), renderInput{Action: tc.action, Pages: []int{1, 2}, Binary: true}, &out); err == nil {
			t.Error("accepted malformed worker reply")
		}
	}
}

func TestMCPPreviewWarnings(t *testing.T) {
	in := renderInput{Action: "render", Pages: []int{2, 1}, Binary: true}
	const header = `RM1 {"count":2,"lengths":[1,1],"warnings":["omitted scan"]`
	for _, scoped := range []bool{true, false} {
		reply := header
		if scoped {
			reply += `,"pageWarnings":[[],[0]],"reduced":[false,true]`
		}
		var out renderedPages
		if err := readRenderReply(strings.NewReader(reply+"}\nxy"), in, &out); err != nil {
			t.Fatal(err)
		}
		const budget = 1 << 20
		values := out.previews(budget)
		clean, scan := values[0].data.(pageImage), values[1].data.(pageImage)
		if len(scan.warnings) != 1 || scan.warnings[0] != "omitted scan" {
			t.Fatal("lost warning")
		}
		if scoped {
			if len(clean.warnings) != 0 || values[0].bytes == 0 || values[1].bytes == 0 || clean.reducedAt != 0 || scan.reducedAt != budget {
				t.Fatal("wrong page-specific preview metadata")
			}
		} else if values[0].bytes != 0 || values[1].bytes != 0 || scan.reducedAt != 0 {
			t.Fatal("cached an unscoped batch warning or inferred reduced quality")
		}
	}
}

func TestMCPPreviewBudget(t *testing.T) {
	const width, count = 1296, 48
	const large, small = 1 << 20, (16 << 20) / count
	m := new(mcpService)
	d := &chatDocument{ID: "scans", Kind: "pdf", PageCount: count}
	s := &sharedView{chatSnapshot: &chatSnapshot{All: true, Ready: true}, vault: "test"}
	key := s.documentKey(d, "jpeg")
	key.width = width
	save := func(n, size, reducedAt, variant int) {
		k := key
		k.page = n
		if variant != 0 {
			k.kind += ":" + strconv.Itoa(variant)
		}
		b := make([]byte, size)
		b[0] = byte(n)
		m.cache.insert(k, cacheValue{pageImage{n: count, jpeg: b, reducedAt: reducedAt}, len(b) + 256})
	}
	pages := make([]int, count)
	m.cache.mu.Lock()
	// Simulate a full-size scan cached by a narrow request, another
	// compressed for a 48-page reply, then a mix of ordinary small pages.
	save(1, large, 0, 0)
	save(1, small, small, small)
	save(2, small, small, 0)
	save(2, large, 0, large)
	// The common preview of page three has already been evicted. There
	// are no document files here, so any unnecessary render will fail.
	save(3, small, small, small)
	for i := range pages {
		pages[i] = count - i
		if i >= 3 {
			save(i+1, 128, 0, 0)
		}
	}
	m.cache.mu.Unlock()
	for range 2 {
		got, err := m.images(t.Context(), s, d, pages, width)
		if err != nil || len(got) != count {
			t.Fatalf("batch: %v", err)
		}
		for i, im := range got {
			if len(im.jpeg) > small || int(im.jpeg[0]) != pages[i] {
				t.Fatal("wrong batch size or order")
			}
		}
		narrow, err := m.images(t.Context(), s, d, []int{2, 1}, width)
		if err != nil || len(narrow) != 2 || len(narrow[0].jpeg) != large || len(narrow[1].jpeg) != large {
			t.Fatalf("reused reduced quality on narrow read: %v", err)
		}
	}
}

func TestMCPPreviewLegacyLimits(t *testing.T) {
	const width, count = 1296, 48
	const budget = (16 << 20) / count
	m := new(mcpService)
	d := &chatDocument{ID: "mixed", Kind: "pdf", PageCount: count}
	s := &sharedView{chatSnapshot: &chatSnapshot{All: true, Ready: true}, vault: "test"}
	k := s.documentKey(d, "jpeg")
	k.width = width
	pages := make([]int, count)
	// Before batchSize, workers divided 16 MiB by the number of misses.
	// One scan can exceed its share while all 48 images still fit together.
	m.cache.mu.Lock()
	for i := range pages {
		k.page = i + 1
		pages[i] = k.page
		size := 128
		if i == 0 {
			size = 1 << 20
		}
		r := renderedPages{Count: count, Images: [][]byte{make([]byte, size)}}
		m.cache.insert(k, r.previews(budget)[0])
	}
	m.cache.mu.Unlock()
	got, err := m.images(t.Context(), s, d, pages, width)
	if err != nil || len(got) != count || len(got[0].jpeg) != 1<<20 || got[0].reducedAt != 0 {
		t.Fatalf("valid mixed selection: %v", err)
	}
	for i := range pages {
		pages[i] = 1
	}
	if _, err := m.images(t.Context(), s, d, pages, width); err == nil || !strings.Contains(err.Error(), "16 MiB") {
		t.Fatalf("accepted previews over aggregate limit: %v", err)
	}
}
