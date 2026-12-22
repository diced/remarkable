# rmcsv MCP performance and validation

On two 87-page test notebooks, `search_content` located seven matching pages in one notebook. `export_pdf` took the returned ID and page numbers and issued a download link. **The two cold tool timings add to 234 ms** with 3,564 bytes of JSON-RPC responses. Downloading the 16,159-byte PDF was a separate HTTP GET. Neither the model nor the client had to assemble page images. The test used a known seven-page match set. It did not infer the assignment boundaries from a single title.

## What changed

- Reads previously held the same two slots as uploads for the entire operation. Authenticated reads now share immutable snapshots and join outstanding requests for the same resource. Different renders can run concurrently, with three worker slots per service and context-aware waiting. The store still serializes grant and head changes per vault.
- Each preview previously sent the whole notebook to a new renderer. The relay now applies the tablet’s sheet-order parser, sends the requested scenes with the paths needed for ordering, and batches missing pages. A 96 MiB, 2,048-entry LRU with a five-minute lifetime caches snapshots, page order, JPEGs, text and PDF output by vault, grant connection, revision and request options. Changing only OCR keeps the visual caches valid. A separate five-minute limit pins recent download references to the same PDF bytes, up to 128 links and 128 MiB. Requests check the current grant, including on download.
- Some SVG backends ignored the highlighter’s CSS darken blend mode and painted fully opaque color. Explicit marker opacity now survives those backends. The renderer reuses the web reader’s PDF copier and vector exporter. Tests check dark ink under translucent yellow in JPEGs and rasterized PDF output, original PDF text and page order. Unsupported artwork can require a raster overlay.
- The first browser approval shares a catalog before the tablet publishes files. Later refreshes preserve the last completed share until replacement. Reconfirming the same All grant no longer replaces ready files with catalog-only data. Unchanged encrypted files are reused. A handwriting-only change wakes the existing tablet work queue without a new signed notebook revision. Clearing the index suppresses its previous results immediately.
- The existing encrypted desktop OCR records supply primary and alternative text. The tablet checks the source version before sharing a separately encrypted copy under All consent. The worker uses the same Rust matching code as desktop Find. PDF.js supplies original PDF text. There is no second persistent search index. Recognition still runs on the desktop. Missing, changed or skipped pages can lack searchable handwriting.

## Comparable measurements

Values are **before → after**. Times are milliseconds. The title search uses `search_library`. The baseline commit `1358474` offered neither content search nor server-side PDF export, so there is no equivalent baseline for those two operations.

| Pages per notebook | Title search | One cold page | Repeated page | Seven images, original 3 calls | Parallel successes | Successful reads/s |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 87 | 0.507 → 0.292 | 685.156 → 315.624 | 228.443 → 1.237 | 639.749 → 374.870 | 2/8 → 8/8 | 8.88 → 60.70 |
| 120 | 0.591 → 0.208 | 183.029 → 120.415 | 160.678 → 1.276 | 527.582 → 371.787 | 2/8 → 8/8 | 10.97 → 67.04 |
| 512 | 1.705 → 0.292 | 173.283 → 119.692 | 172.297 → 1.222 | 551.291 → 375.579 | 2/8 → 8/8 | 10.76 → 64.76 |

| Pages | Go allocation per repeated read, bytes | Go allocation per cold read, bytes | Peak child RSS, MiB | Repeated response, bytes | Seven-image response, original 3 calls, bytes |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 87 | 5,246,091 → 793,620 | 5,277,632 → 1,770,696 | 186.4 → 170.3 | 123,532 → 124,086 | 866,996 → 867,346 |
| 120 | 6,560,944 → 825,526 | 6,590,688 → 1,794,416 | 186.4 → 170.6 | 123,533 → 124,087 | 867,003 → 867,349 |
| 512 | 22,683,171 → 853,622 | 22,734,472 → 2,254,864 | 191.7 → 170.6 | 123,533 → 124,087 | 867,003 → 867,349 |

Default image payloads grew slightly. For compact results, use search excerpts, `mode: "ocr"`, smaller preview widths or direct PDF delivery. On the 512-page fixture, the legacy seven-image client allocated 75,305,304 Go bytes before and 10,389,240 after across its three calls.

## New operations

Each cell with two timings shows **cold / warm** in milliseconds. The PDF tool returns a resource link by default. Repeated calls reuse the PDF and issue fresh links.

| Pages | Phrase search | Seven-page PDF | Seven images in one call | Search JSON bytes | PDF link JSON bytes | PDF bytes |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 87 | 105.110 / 2.508 | 128.673 / 0.207 | 189.303 / 7.718 | 3,080 | 484 | 16,159 |
| 120 | 103.191 / 2.372 | 101.630 / 0.233 | 167.806 / 7.445 | 3,080 | 484 | 16,159 |
| 512 | 155.370 / 3.038 | 106.122 / 0.254 | 171.383 / 6.871 | 3,082 | 484 | 16,159 |

A cold **512-page full export** took 413.670 ms, allocated 27,637,760 Go bytes, returned 490 bytes of JSON and delivered 1,136,843 PDF bytes. A cold scan of both 512-page books allocated 42,022,584 Go bytes including native text extraction. A warm scan allocated 563,827. Seven-page export allocated 969,112 bytes cold and 151,512 warm. The single seven-image call returned 867,087 bytes.

## Method and limits

- Same Darwin ARM64 host, Go 1.26.10, Node 26.15.0 for local HTTP-handler measurements, Rust 1.97.1 for the new matcher. The shipping image uses Node 24. Both Linux architectures built. A separate network-disabled ARM64 container ran the actual worker, two-tool workflow, link and permission tests. Its 87-page cold search and export measured 101.860 and 117.301 ms respectively.
- The [benchmark harness](internal/relay/mcp_benchmark_test.go) creates disposable signed heads, OAuth grants, encrypted shared chunks, and two notebooks of each size. Each synthetic v5 page has 12 strokes with 32 points each. The additional tools fixture supplies synthetic OCR text on all pages, with a matching phrase on pages 41–47 of just the first notebook. A separate [interoperability test](internal/library/mcp_ocr_test.go) uses a Rust-generated recognition fixture. The timings exclude desktop recognition, tablet publication, network transport, model thinking time and ChatGPT UI. Real pages, especially complex PDFs and raster overlays, can cost more.
- The handler receives authenticated MCP JSON-RPC through Go’s HTTP test recorder. The baseline ran before production changes. Title timings average ten calls. Repeat page, warm search and warm range timings average five. Warm exports average three. Cold values are single samples with empty relevant application caches. The first size also pays startup costs. OS file caches were not flushed. The original seven-image sequence uses 3+3+1 pages after priming the first page. The parallel burst requests the same uncached page across two different books, four requests per book. Throughput counts successes only.
- Response sizes include the complete JSON-RPC body. Allocations use the change in Go TotalAlloc per operation. Child peak RSS is the macOS RUSAGE_CHILDREN high-water mark through the parallel test, cumulative across sizes. It excludes the Go host, concurrent sums and subsequent export tests. These measurements do not estimate total production memory requirements.
- Search ranks each bounded scan window, up to 20,000 pages or 32 MiB of text input. A cursor continues the scan. Check `partial` and warnings. The default result limit is 20 hits. Images are limited to 48 and 16 MiB per response and 8 million pixels each. The renderer accepts up to 256 MiB of source bytes, returns up to 16 MiB of extracted text internally and up to 64 MiB of PDF output. See the [connection guide](CHATGPT.md) for consent and setup.

## Run again

From `services/rmcsv`, use the same dependencies as the release image. The renderer build clears its output directory, so compile the matcher after building the renderer.

```sh
(cd site && pnpm install --frozen-lockfile && pnpm build:renderer)
rustc --edition=2024 -O search/main.rs -o site/renderer-dist/search
export RMCSV_MCP_RENDERER_DIR="$PWD/site"
RMCSV_BENCH=1 go test -count=1 -run '^TestMCPMeasurements' -v ./internal/relay
go test -mod=readonly -race ./...
go build ./...
go vet ./...
(cd site && node --experimental-strip-types --test test/*.test.ts)
```
