//go:build linux || darwin

package relay

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"rmcsv/internal/wire"
)

func benchScene(n int) []byte {
	b := bytes.NewBufferString("reMarkable .lines file, version=5          ")
	u := func(i int) { b.Write(binary.LittleEndian.AppendUint32(nil, uint32(i))) }
	f := func(v float64) { u(int(math.Float32bits(float32(v)))) }
	u(1)
	u(12)
	for j := range 12 {
		u(4)
		u(0)
		u(0)
		f(5)
		u(0)
		u(32)
		for k := range 32 {
			for _, v := range []float64{100 + float64(k*28), float64(90+112*j) + 12*math.Sin(float64(n+k+j)), 1, 0, 5, 1} {
				f(v)
			}
		}
	}
	return b.Bytes()
}

func benchMCP(t *testing.T, count int) (http.Handler, string, string) {
	t.Helper()
	_, h, token, id := benchMCPFixture(t, count, false)
	return h, token, id
}

func benchMCPWithOCR(t *testing.T, count int) (*mcpService, http.Handler, string, string) {
	t.Helper()
	return benchMCPFixture(t, count, true)
}

func benchMCPFixture(t *testing.T, count int, withOCR bool, customize ...func(*chatDocument, func(string, []byte))) (*mcpService, http.Handler, string, string) {
	t.Helper()
	return benchMCPBooks(t, 2, count, withOCR, customize...)
}

func benchMCPBooks(t *testing.T, books, count int, withOCR bool, customize ...func(*chatDocument, func(string, []byte))) (*mcpService, http.Handler, string, string) {
	t.Helper()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	st, err := Open(t.TempDir(), randomID())
	check(err)
	t.Cleanup(func() { st.Close() })
	pub, priv, err := ed25519.GenerateKey(nil)
	check(err)
	vault := hex.EncodeToString(pub)
	check(st.register(vault, credentials{ReadHash: randomID(), WriteHash: randomID()}))
	h := wire.Head{Vault: vault, Sequence: 1, Manifest: tokenHash("opaque")}
	msg, err := h.SigningBytes()
	check(err)
	h.Signature = ed25519.Sign(priv, msg)
	check(st.putObject(vault, h.Manifest, strings.NewReader("opaque")))
	check(st.commit(vault, h))
	m := &mcpService{store: st, origin: "https://notes.example", uploads: make(chan struct{}, 2), flows: map[string]mcpFlow{}}
	token := vault + "." + randomID()
	g := mcpGrant{Mode: "catalog", Connection: randomID(), Resource: m.resource(), Recipient: randomID(), AccessHash: tokenHash(token), AccessUntil: time.Now().Add(time.Hour), All: true, AutoProof: randomID(), AutoHead: h.ID(), capability: make([]byte, 32)}
	// Model a current tablet so handwriting-only reads can use its verified
	// page order. Legacy compatibility is covered by TestMCPUnverifiedPageOrder.
	g.AutoProjection = wire.MCPProjectionVersion
	g.AccessBox, err = g.wrapCapability(token)
	check(err)
	dir := m.mcpChunkDir(vault, g.Connection)
	check(os.MkdirAll(dir, 0700))
	snap := wire.MCPSnapshot{All: true, Ready: true, Created: time.Now().UnixMilli(), Base: base64.StdEncoding.EncodeToString(h.Signature)}
	for j := range books {
		id := fmt.Sprintf("10000000-0000-4000-8000-%012d", j)
		doc := chatDocument{ID: id, Title: fmt.Sprintf("Notebook %d", j+1), Kind: "notebook", PageCount: count}
		add := func(name string, b []byte) {
			hash := sha256.Sum256(b)
			f := wire.MCPFile{Hash: hex.EncodeToString(hash[:]), Path: name, Size: int64(len(b))}
			box, aad, err := wire.MCPFileBox(vault, g.Connection, g.capability, f.Hash)
			check(err)
			data := box.Seal(nil, nil, b, aad)
			addr := tokenHash(string(data))
			check(os.WriteFile(filepath.Join(dir, addr), data, 0600))
			f.Chunks = []string{addr}
			doc.Files = append(doc.Files, f)
		}
		var ids []string
		for i := range count {
			name := fmt.Sprintf("page-%d", i)
			ids = append(ids, name)
			add(id+"/"+name+".rm", benchScene(i))
		}
		content, _ := json.Marshal(map[string]any{"pages": ids, "pageCount": count})
		add(id+".content", content)
		if withOCR {
			recognized := make([]wire.MCPOCRPage, count)
			for i := range recognized {
				page := i + 1
				text := fmt.Sprintf("Lecture %d, page %d. Review today's discussion.", j+1, page)
				if j == 0 && page >= 41 && page <= 47 {
					text = fmt.Sprintf("Handwritten assignment, question %d. Show your work.", page-40)
				}
				recognized[i] = wire.MCPOCRPage{Number: page, Text: text}
			}
			ocr, err := json.Marshal(recognized)
			check(err)
			add(id+".ocr", ocr)
			doc.OCRVersion = tokenHash(id)
		}
		for _, apply := range customize {
			apply(&doc, add)
		}
		snap.Documents = append(snap.Documents, doc)
	}
	sealed, err := snap.Seal(vault, g.Connection, g.capability)
	check(err)
	check(m.saveGrant(vault, &g, sealed))
	return m, m.handler(st), token, snap.Documents[0].ID
}

func benchMCPCall(h http.Handler, token, name string, args any) ([]byte, bool) {
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	r := httptest.NewRequest("POST", "https://notes.example/mcp", bytes.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("MCP-Protocol-Version", "2025-06-18")
	r.Header.Set("Accept", "application/json, text/event-stream")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	b := w.Body.Bytes()
	return b, w.Code == 200 && !bytes.Contains(b, []byte(`"isError":true`)) && !bytes.Contains(b, []byte(`"error":`))
}

func measureMCP(t *testing.T, label string, n int, fn func() (int, bool)) {
	t.Helper()
	runtime.GC()
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	start := time.Now()
	var total int
	for range n {
		l, ok := fn()
		if !ok {
			t.Fatalf("%s failed", label)
		}
		total += l
	}
	ms := float64(time.Since(start).Microseconds()) / 1000 / float64(n)
	runtime.ReadMemStats(&b)
	t.Logf("%s n=%d mean_ms=%.3f bytes=%d Go_alloc=%d", label, n, ms, total/n, (b.TotalAlloc-a.TotalAlloc)/uint64(n))
}

func TestMCPMeasurements(t *testing.T) {
	if os.Getenv("RMCSV_BENCH") == "" {
		t.Skip("opt-in synthetic HTTP measurements")
	}
	for _, size := range []int{87, 120, 512} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			h, token, id := benchMCP(t, size)
			call := func(name string, args any) (int, bool) {
				b, ok := benchMCPCall(h, token, name, args)
				return len(b), ok
			}
			pages := func(doc string, p ...int) (int, bool) {
				return call("read_pages", map[string]any{"id": doc, "pages": p})
			}
			measureMCP(t, "title", 10, func() (int, bool) { return call("search_library", map[string]string{"query": "notebook"}) })
			measureMCP(t, "page_cold", 1, func() (int, bool) { return pages(id, 41) })
			measureMCP(t, "page_repeat", 5, func() (int, bool) { return pages(id, 41) })
			measureMCP(t, "seven_legacy", 1, func() (int, bool) {
				total := 0
				for _, p := range [][]int{{41, 42, 43}, {44, 45, 46}, {47}} {
					n, ok := pages(id, p...)
					if !ok {
						return 0, false
					}
					total += n
				}
				return total, true
			})
			var wg sync.WaitGroup
			gate := make(chan struct{})
			var results [8]bool
			for i := range results {
				wg.Go(func() { <-gate; _, results[i] = pages(fmt.Sprintf("10000000-0000-4000-8000-%012d", i%2), 49) })
			}
			start := time.Now()
			close(gate)
			wg.Wait()
			elapsed := time.Since(start)
			good := 0
			for _, ok := range results {
				if ok {
					good++
				}
			}
			var usage syscall.Rusage
			syscall.Getrusage(syscall.RUSAGE_CHILDREN, &usage)
			t.Logf("parallel good=%d/8 total_ms=%d successful_ops_s=%.2f max_child_rss=%d", good, elapsed.Milliseconds(), float64(good)/elapsed.Seconds(), usage.Maxrss)
		})
	}
}

// Keep client-side decoding and assertions outside the handler timings. A
// download is a separate HTTP exchange, and not part of the MCP link payload.
type measuredToolResult struct {
	StructuredContent json.RawMessage
	Content           []struct {
		Type, URI, Text string
		Size            int
	}
}

func TestMCPMeasurementsTools(t *testing.T) {
	if os.Getenv("RMCSV_BENCH") == "" {
		t.Skip("opt-in synthetic HTTP measurements")
	}
	for _, size := range []int{87, 120, 512} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			m, h, token, id := benchMCPWithOCR(t, size)
			vault, _, _ := strings.Cut(token, ".")
			tool := func(label string, n int, name string, args any) measuredToolResult {
				t.Helper()
				var payload []byte
				measureMCP(t, label, n, func() (int, bool) {
					var ok bool
					payload, ok = benchMCPCall(h, token, name, args)
					return len(payload), ok
				})
				var response struct{ Result measuredToolResult }
				if err := json.Unmarshal(payload, &response); err != nil {
					t.Fatal(err)
				}
				return response.Result
			}
			search := func(label string, n int) []contentHit {
				t.Helper()
				reply := tool(label, n, "search_content", map[string]string{"query": "handwritten assignment", "match": "phrase"})
				var result contentResults
				if err := json.Unmarshal(reply.StructuredContent, &result); err != nil {
					t.Fatal(err)
				}
				if result.Partial || result.Documents != 2 || result.Pages != 2*size || len(result.Hits) != 7 {
					t.Fatalf("unexpected search coverage: docs=%d pages=%d hits=%d warnings=%v", result.Documents, result.Pages, len(result.Hits), result.Warnings)
				}
				for i, hit := range result.Hits {
					if hit.ID != id || hit.Page != 41+i {
						t.Fatalf("unexpected search result %d: document %s page %d", i, hit.ID, hit.Page)
					}
				}
				return result.Hits
			}
			export := func(label string, n int, args any) {
				t.Helper()
				reply := tool(label, n, "export_pdf", args)
				var url string
				var expected int
				for _, part := range reply.Content {
					if part.Type == "resource_link" {
						if url != "" {
							t.Fatal("expected a single PDF link")
						}
						url, expected = part.URI, part.Size
					}
				}
				if !strings.HasPrefix(url, m.origin+"/mcp/exports/") || expected <= 0 {
					t.Fatal("missing PDF link or PDF size")
				}
				measureMCP(t, label+"_download", 1, func() (int, bool) {
					w := httptest.NewRecorder()
					h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, url, nil))
					return w.Body.Len(), w.Code == http.StatusOK && w.Body.Len() == expected && wire.HasPDFMarkers(w.Body.Bytes())
				})
			}
			search("search_content_cold", 1)
			hits := search("search_content_warm", 5)
			pages := make([]int, len(hits))
			for i, hit := range hits {
				pages[i] = hit.Page
			}
			selected := map[string]any{"id": hits[0].ID, "pages": pages}
			export("export_seven_cold", 1, selected)
			export("export_seven_warm", 3, selected)

			m.cache.forget(vault)
			for _, run := range []struct {
				label string
				n     int
			}{{"seven_range_cold", 1}, {"seven_range_warm", 5}} {
				reply := tool(run.label, run.n, "read_pages", map[string]string{"id": id, "page_range": "41-47"})
				var images int
				for _, part := range reply.Content {
					if part.Type == "image" {
						images++
					}
				}
				if images != 7 {
					t.Fatalf("expected seven images, got %d", images)
				}
			}
			if size == 512 {
				m.cache.forget(vault)
				export("export_full_cold", 1, map[string]string{"id": id})
			}
		})
	}
}

// Many notebooks exercise the cost of checking native typed text across
// a library, even when the matching words occur only in recognized ink.
func TestMCPMeasurementsNotebooks(t *testing.T) {
	if os.Getenv("RMCSV_BENCH") == "" {
		t.Skip("opt-in synthetic HTTP measurements")
	}
	for _, row := range [][2]int{{12, 87}, {32, 87}, {5, 512}} {
		books, pages := row[0], row[1]
		t.Run(fmt.Sprintf("%dx%d", books, pages), func(t *testing.T) {
			m, h, token, id := benchMCPBooks(t, books, pages, true)
			vault, _, _ := strings.Cut(token, ".")
			for _, run := range []struct {
				label string
				n     int
			}{{"books_cold", 3}, {"books_warm", 10}} {
				var payload []byte
				measureMCP(t, run.label, run.n, func() (int, bool) {
					if run.label == "books_cold" {
						m.cache.forget(vault)
					}
					var ok bool
					payload, ok = benchMCPCall(h, token, "search_content", contentSearchInput{Query: "handwritten assignment", Match: "phrase"})
					return len(payload), ok
				})
				var response struct {
					Result struct{ StructuredContent contentResults }
				}
				if err := json.Unmarshal(payload, &response); err != nil {
					t.Fatal(err)
				}
				result := response.Result.StructuredContent
				if result.Partial || result.Documents != books || result.Pages != books*pages || len(result.Hits) != 7 || result.Hits[0].ID != id {
					t.Fatalf("wrong coverage: %+v", result)
				}
			}
		})
	}
}
