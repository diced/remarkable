# rmcsv MCP performance and validation

**Finding seven assignment pages and exporting them took 121 ms across two local tool calls**, down from 200 ms on the same machine. These are sums of the median cold timings for `search_content` and `export_pdf`. The updated tools returned 3,746 bytes of JSON-RPC including revision information and a link. Fetching the 16,839-byte PDF was a separate HTTP GET. With `source: "handwriting"` the two timings add to 71 ms.

The test uses two 87-page notebooks. Only pages 41–47 of the first contain the matching phrase. A single matching heading cannot establish the end of an assignment. [Using the tools](CHATGPT.md#find-and-export-an-assignment) explains how to pass the page numbers, guard the revision and include neighboring pages.

## Reproducing the export

The renderer and hosted reader use the same page geometry, pen paths, templates, marker blending and PDF composition. The worker can send binary PDF and image bytes directly to the relay. Older JSON replies are still accepted. Simple eraser cuts clip vector paths. Complex cuts can require transparent raster overlays. Original PDF content stays underneath. These operations are **unsuitable for redaction**. Original data may still exist under masks or on hidden layers.

For the visual comparison, the same synthetic inputs went through the native Rust exporter, the browser and the separate MCP process. The inputs covered modern and legacy ink, variable widths and colors, highlighters, ruled paper, rotation, annotated PDFs, embedded images, typed text and difficult eraser cuts. Each pair was rendered with the same PDF engine. A pixel counted as different if any color channel differed by more than 16 of 255. Foreground includes the ink from either image.

| Example | Original MCP vs native, differing foreground | Updated MCP vs native |
| --- | ---: | ---: |
| Mixed pens, widths and highlighters | 61.6% | 1.4% |
| Embedded capture with eraser | 81.8% | 0% |
| Marked-up original PDF | 72.9% | 0.5% |

All 40 Chromium and MCP sheets matched at this threshold in both Quartz and Poppler at 144 dpi. Quartz also matched all 40 sheets from each of the packaged Linux renderers to Chromium. With Firefox, two sheets differed. With WebKit, seven differed. Those differences were confined to edges on raster fallback pages, with all sampled pen and highlighter crossing colors intact. Text-only labels, font fallback, antialiasing and rotated PDF box representation can still differ from the desktop. The [ink tests](site/test/inkExport.test.ts) exercise both the structure and the rendered output.

Two color errors appeared only at intersections. Splitting the template from the ink removed the opaque white base for gray and pink marks on dotted paper. Painting that base restored the same RGB (191, 85, 191) as blank paper. A winding area erase could also force a PDF overlay into a raster fallback that applied translucent pen twice. Isolating consecutive paint operations restored the blue channel from 48 to 96 when the pen went down before the yellow marker. The opposite order correctly produced 48.

The original PDF stays selectable. For complex raster overlays the exporter handles up to six passes, with a combined limit of about 67 million characters of repeated artwork. Above that budget it uses two passes and warns that translucent overlaps may differ. This limit does not affect ordinary vector pages. Check the other tool warnings for unavailable scripts, unreadable originals and rasterized artwork.

### From native handwriting to a seven-page PDF

A second trial used the macOS Vision recognizer with 87 synthetic v6 pen scenes, including 80 unrelated lecture pages. Each of sheets 41–47 had a hand-plotted “Oceanography assignment” heading, a graph, questions and a highlighter. A test desktop published its encrypted recognition records to a local vault. A browser approved sharing and a test MCP client searched the shared handwriting, then exported the returned range and revision. The desktop stopped before the two calls. With race detection enabled, three browser trials took 35–39 seconds for initial recognition. Once shared, the median call times were 12 ms for compact search and 126 ms for the PDF link, with 1,846 bytes of JSON-RPC in total. Downloading the PDF was a separate GET.

The seven sheets were byte-identical between the hosted UI and MCP in Chromium, Firefox and WebKit. The 84,732-byte PDF retained 2,152 vector strokes and seven Darken blends. All widths, RGB values and point sequences matched the desktop export. Before matching native decimal rounding, 169 widths and one path differed by 0.01 units. Quartz still showed differences above the threshold on 917 of 403,217 foreground pixels (0.23%). All seven headings matched. Some chart labels were misread, so this example does not measure general handwriting accuracy.

The [512-sheet trial](../../PERFORMANCE.md#native-reader) repeated the workflow after changing page 500 and syncing the recognition records to a fresh desktop session. With approval in a 390-pixel WebKit viewport, compact search took 19 ms and export took 125 ms under the Go race detector. Both WebKit and MCP returned the same PDF bytes as in the 87-page trial.

## Measurements

The baseline is `4c3c628`, which already supported content search, cached previews and PDF export. The earlier transition from `1358474` removed the two-upload bottleneck for independent reads. Both versions tested here completed all eight concurrent reads in each burst.

Times below are milliseconds per call. Each cell compares the original result with the updated result. The default phrase search includes synced handwriting, typed pages and embedded PDF text when present.

| Pages per notebook | Cold phrase search | Cold seven-page PDF | Cold preview | Repeated preview |
| ---: | ---: | ---: | ---: | ---: |
| 87 | 98.44 → 53.33 | 101.87 → 67.43 | 120.96 → 65.24 | 1.20 → 1.22 |
| 120 | 101.41 → 55.88 | 102.32 → 67.23 | 119.18 → 60.66 | 1.15 → 1.23 |
| 512 | 145.90 → 75.66 | 102.69 → 69.58 | 115.97 → 61.92 | 1.18 → 1.17 |

| Operation, 512 pages per notebook | Original ms | Updated ms | Original → updated Go allocation, decimal MB | Original → updated response bytes |
| --- | ---: | ---: | ---: | ---: |
| Title search | 0.30 | 0.32 | 0.24 → 0.25 | 898 → 1,082 |
| Cold phrase search | 145.90 | 75.66 | 42.03 → 16.94 | 3,082 → 3,264 |
| Warm phrase search | 2.73 | 2.67 | 0.56 → 0.41 | 3,082 → 3,264 |
| Cold seven-page PDF link | 102.69 | 69.58 | 0.97 → 0.55 | 484 → 484 |
| Repeated PDF link | 0.25 | 0.19 | 0.15 → 0.05 | 484 → 484 |
| Cold full PDF link | 405.43 | 338.65 | 27.63 → 10.19 | 490 → 490 |
| Seven cold images | 167.10 | 100.89 | 14.06 → 11.88 | 867,087 → 868,223 |
| Seven cached images | 6.65 | 7.21 | 5.56 → 4.89 | 867,087 → 868,223 |

The full PDF grew from 1,136,844 to 1,186,195 bytes. On the 512-page fixture, concurrent throughput rose from 65.3 to 121.0 successful reads/s and peak child RSS through that step fell from 170.5 to 106.3 MiB. The warm seven-image response took 0.56 ms longer. The title and search replies include more information for follow-up calls. Choose text or a PDF link to avoid sending large image payloads through the conversation.

A separate check exported one entire 512-page book and then requested it again using `page_range: "all"`. Previously the second spelling rendered another copy. Across three trials its median dropped from 331.14 to 0.28 ms, and the links held 1,186,195 bytes instead of 2,372,390. An explicit `1-512` can also reuse that file when the renderer confirmed it has exactly 512 sheets. A shorter or reordered selection stays independent.

| Additional cold request | 87 pages, ms | 512 pages, ms | JSON bytes at 512 |
| --- | ---: | ---: | ---: |
| Handwriting-only search across both books | 3.11 | 4.81 | 3,264 |
| Seven pages of handwriting text | 0.58 | 1.89 | 733 |
| Seven pages of all text | 42.54 | 44.20 | 733 |
| Seven pages of text and 432px previews | 63.43 | 65.08 | 184,706 |
| Document inspection | 47.81 | 69.29 | 948 |

A repeated inspection of the 512-page book took 0.20 ms. Restricting a request to handwriting skips the document renderer and uses the existing recognition records. Desktop recognition and publication still have to complete first.

### Searching a larger library

For a whole-library search the relay groups small native notebooks so that one process can check several for typed text. The same worker still decodes each notebook with its own file map. The relay keeps results under separate document revisions. PDFs, selective page requests and handwriting-only queries skip this grouping. A failed group retries the individual documents.

The following table isolates grouping by enabling and disabling it on the updated code. The [notebook benchmark](internal/relay/mcp_benchmark_test.go) ran five interleaved pairs, averaging three cold and ten warm requests per run. Values are medians in milliseconds. All runs returned the same page coverage and seven matching sheets.

| Notebooks × pages | Cold, individual → grouped | Warm, individual → grouped |
| --- | ---: | ---: |
| 12 × 87 | 289.67 → 74.55 | 2.69 → 2.63 |
| 32 × 87 | 786.94 → 174.39 | 3.28 → 3.30 |
| 5 × 512 | 207.21 → 123.56 | 3.05 → 3.07 |

For the two-book handwriting query, `compact: true` reduced the full search response from 3,262 to 1,018 bytes. The single group contained `page_range: "41-47"` and the first excerpt. Passing this range and its document revision to `export_pdf` returned a 484-byte reply with the seven-page link.

In a separate matcher-only comparison, reusing a buffer for short alternate readings and fast normalization of ASCII text reduced phrase search from 24.25 to 19.71 ms, keyword search from 20.95 to 16.32 ms and fuzzy search from 27.90 to 23.30 ms. These are medians of nine randomized pairs on roughly 8 MiB of mixed-case English input, including process startup. Mixed scripts changed little. An extreme case rotating a 980 KiB alternate between 32 slots slowed from 18.32 to 19.41 ms. A comparison of 3,000 randomized queries over 142,577 input pages found identical ranked output and snippets.

### Selecting a few pages of a large document

The [selection test](internal/relay/mcp_selection_benchmark_test.go) adds 64 unrelated 512 KiB attachments to one 512-sheet book and clears the share cache before each request. The relay reads the manifest and selected scenes, then supplies only the assets they can reference. This preserves cross-page captures while avoiding unrelated file reads.

| Operation | Original → updated ms | Original → updated Go allocation, decimal MB |
| --- | ---: | ---: |
| One preview at 432 px | 156.83 → 54.39 | 105.49 → 2.66 |
| One page of text | 126.13 → 44.00 | 124.37 → 2.60 |
| Search pages 41–47 | 123.64 → 47.37 | 124.46 → 2.78 |
| Export pages 41–47 | 156.16 → 73.15 | 105.44 → 2.60 |

The separate [transfer test](internal/relay/mcp_transport_benchmark_test.go) exports 24 synthetic JPEGs as a 12.47 MB PDF. Generating the PDF and transferring it back to Go took 166.96 → 82.81 ms and allocated 54.43 → 12.50 MB in Go. This excludes the grant lookup, cache and HTTP delivery.

### Dense pen strokes

The [standalone benchmark](site/test/benchmarkInk.ts) creates distinct v6 scenes, each with 12 strokes and 3,370 samples including variable pressure, speed, pen widths and overlapping markers. The worker starts fresh for each trial. Timings include process startup and output transfer. A separate PDF parse checks page count after timing.

| Sheets | Original ms | Updated ms | Original → updated PDF bytes |
| ---: | ---: | ---: | ---: |
| 7 | 376 | 251 | 766,902 → 862,899 |
| 87 | 3,257 | 2,124 | 9,527,524 → 10,723,266 |
| 512 | Rejected | 11,907 | No PDF → 63,101,731 |

The old worker rejected the largest example based on uncompressed commands. The new worker checks compressed streams and the finished PDF against the output budget. The denser vector output preserves more stroke detail at the cost of larger files. A separate run used 355 MiB peak renderer RSS on macOS. Quartz found visible content on all 512 sheets. Real notebooks with many scanned pages or intricate drawings can still need smaller export ranges.

### Delivery under load

In a separate local trial, one encrypted 512-sheet book contained the dense scenes above and synthetic handwriting recognition records. Compact phrase search took 6.4 ms. Passing its revision and range into `export_pdf` brought the total to 271 ms for **seven sheets in two calls**. The resulting PDF was 863,033 bytes.

Eight simultaneous requests for that whole book returned eight distinct links in 11.39 seconds. The nine links including the selection retained two PDFs totaling 63,964,764 bytes. Eight parallel HTTPS downloads on loopback, including additional byte-range checks, took 245 ms. All eight full downloads had the same hash. Revocation released both files from the link store and every URL returned 404. These are single-run handler and delivery checks. The assertions also passed under the Go race detector.

Two longer local HTTPS runs exercised the actual cache and token lifetimes during development. The first ran for 65 minutes and confirmed that the five-minute link expired and a new export returned the same bytes. The second ran for 68 minutes, with 33 signed renames, eight page edits and over 1,100 concurrent tool calls in bursts of eight. The preceding copy remained available while a new revision was being prepared. Renames uploaded no new document chunks. Both runs renewed access after an hour, verified the restored files and confirmed revocation on disconnect.

A repeat with the updated transfer code ran for 23 minutes. It exercised 11 more renames, two more page edits, recovery of the new recognition records, restore verification and disconnect. The dense 512-page test also passed again under race detection. All eight downloads matched and the server retained one copy of the full PDF plus one seven-page selection.

A 512-page cache test sent 2,052 requests in groups of 12, mixing status, inspection, handwriting search and page reads at two preview sizes. A second run without pauses added two more sizes to force eviction. All 2,820 calls succeeded under race detection. After every burst the test verified that pending work had drained and that both cache limits held. The final cache held 1,560 entries totaling 100,653,308 bytes, just under 96 MiB. The process also needs memory for active requests, worker processes and download links.

### Dense preview measurements

The renderer now draws ordinary strokes directly. For ballpoint texture it clips to the pen outline and fills the original texture inside it. This avoids intersecting thousands of tiny rectangles with the page boundary. Eraser-only masks still use the SVG path when there are no blends or captures.

| Same dense input as the PDF benchmark | Original ms | Updated ms | Original → updated JPEG bytes |
| --- | ---: | ---: | ---: |
| One 1440 px preview | 325 | 84 | 247,989 → 250,484 |
| Seven 432 px previews | 1,279 | 196 | 343,071 → 350,327 |

These are medians of three alternating runs per version. Decoding all returned JPEGs checked dimensions outside the timed interval. Preview edges can differ slightly with antialiasing. In a separate Linux ARM64 Node 24 comparison of just the drawing change, seven dense previews took 1,407 → 238 ms. One plain ink preview took 47 → 45 ms on Linux. Platform-specific SVG startup costs make the macOS cold-preview gain larger.

## Method and constraints

- Measurements ran on the same Apple silicon Mac with Go 1.26.10, Node 26.15.0 and Rust 1.97.1. The release image uses Node 24. Handler timings exclude desktop OCR, tablet sync and network delivery. The separate Vision and HTTPS trials include the steps described above. No trial includes ChatGPT or model latency.
- Both Linux images started without external networking as the packaged unprivileged user. Search, PDF download and preview requests succeeded before and after restart using the existing grant. An old download link failed after restart and a new export matched the first. Mixed AMD64 emulation on Apple silicon intermittently crashed the worker before it read its input. Running both Go and Node under QEMU passed the full functional suite twice. Native AMD64 hardware remains unverified.
- The [handler benchmark](internal/relay/mcp_benchmark_test.go) creates disposable signed heads, grants, encrypted chunks and two synthetic books per size. Each v5 page contains 12 strokes with 32 points each. Separate fixtures add recognition text. The [interoperability test](internal/library/mcp_ocr_test.go) also exercises a Rust-generated record.
- Handler results are medians of five runs. The extra selection and transfer baselines use three runs. Each run averages ten title searches, five repeated previews or warm searches, and three repeated links or cache-cleared selection trials. Cold calls start with the relevant application cache empty. OS caches were left intact. The dense benchmark uses three runs for 7 and 87 sheets and one for 512.
- Response sizes count full JSON-RPC bodies, except where PDF bytes are explicitly listed. Go allocation is the change in TotalAlloc per call. Child RSS is the cumulative macOS high-water mark for a single child through the parallel step. It excludes the Go process and concurrent sums. Four requests for the same uncached page in each of two books make up the parallel burst.
- The relay limits rendering to three workers. Matching operations share in-flight work. Revision-aware caches have a 96 MiB budget, at most 2,048 entries and a five-minute lifetime. The relay keeps up to 128 download tickets and 128 MiB of PDFs for five minutes. Several links to one cached PDF count its bytes once. Grant validation also runs at download time.
- The default search returns up to 20 hits per window. Check `partial`, `next_cursor` and warnings. The scan budget is 20,000 pages or 32 MiB of input. Images are limited to 48 and 16 MiB per response with at most 8 million pixels each. The renderer accepts up to 256 MiB of source data and returns up to 16 MiB of internal text or 64 MiB of PDF output.

## Repeat the tests

Run from `services/rmcsv`. Build the Rust matcher after the renderer because the renderer build clears its output directory.

```sh
(cd site && pnpm install --frozen-lockfile && pnpm build:renderer)
rustc --edition=2024 -O search/main.rs -o site/renderer-dist/search
export RMCSV_MCP_RENDERER_DIR="$PWD/site"
RMCSV_BENCH=1 go test -mod=readonly -count=5 -run '^TestMCPMeasurements' -v ./internal/relay
(cd site && for n in 7 87 512; do node --experimental-strip-types test/benchmarkInk.ts "$n"; done)
(cd site && node --experimental-strip-types test/benchmarkInk.ts 7 432)
go test -mod=readonly -race ./...
go test -mod=readonly -run '^$' -bench '^BenchmarkMCPInitialShare$' -benchtime=1x -benchmem -count=3 ./internal/library
go build ./...
go vet ./...
(cd site && node --experimental-strip-types --test test/*.test.ts)
```
