# Connect ChatGPT to rmcsv

**“@rmcsv find the handwritten assignment about induction and export those seven pages as a PDF.”**

Your rmcsv server hosts the tools at `/mcp`. Your computer can be off. ChatGPT can use the last shared copy while your tablet sleeps. Choose **All documents and pages** once to include future synced documents automatically. The tablet applies queued changes during two-way sync.

## Choose what to share

| Permission | Tools | Example |
| --- | --- | --- |
| Create new items | `upload_pdf`, `upload_epub`, `create_note`, `create_folder` | “Save this answer as a note called Packing list.” |
| Search and read shared pages | `search_library`, `list_folder`, `get_document_info`, `read_pages`, `export_pdf`, `get_sync_status` | “Show my favorite notebooks. Which ones have pages I can summarize?” |
| Search document contents with All enabled | `search_content` | “Find the handwritten assignment on induction.” |
| Organize existing items | `rename_item`, `move_item`, `set_favorite` | “Move the 2025 handbook to Archive.” |

Every new connection can create items. Search and organization have separate opt-in controls. Organization requires search. There is no delete tool.

- **Create** allows one PDF or EPUB per call, up to 64 MiB, plus new folders and text notes. Notes are reflowable EPUBs with up to 32 KiB of plain text. You can annotate them on the tablet. Their text is read-only.
- **Search** shares a copy of signed titles, folder paths, IDs, types, favorites and modification dates, excluding Trash and pending changes. Search matches titles and paths. Use `match: "terms"` to find several words across both, `folder_id` for a whole subtree or `list_folder` for direct children. Check `availability` and `handwriting_ocr` before requesting a document. Sync status reports the signed revision, queue counts and whether the shared catalog is current.
- **All documents and pages** automatically includes current and future synced notebooks, PDFs, EPUBs, annotations, page assets and synced recognition text outside Trash. Bring the updated tablet online once. It publishes a separate encrypted copy and reuses unchanged files on later syncs. The server renders only when asked, even with your browser closed. The 60-page selection limit does not apply. Allow space for a second copy of the shared documents and time for the first transfer.
- **Catalog and selected pages** lets you share titles alone or add specific page images. Select a document before entering a page range or choosing **All pages** for that document. Choose up to 60 pages, limited to 1 MiB per image and 16 MiB total including the catalog and encoded pages. **Refresh automatically when my tablet syncs** keeps the catalog current and tracks the selected native page IDs through reordering. A fresh tablet preview can replace an edited page at lower resolution. When a preview is unavailable the last image retains its capture date. New pages require a new selection.
- **Organize** allows moves, renames and favorite changes. The tablet verifies permission and checks each change against the signed revision you shared. Changes to the same item can conflict. Wait until the tablet syncs and the catalog is current before making another edit to that item.

## Find and export an assignment

For handwriting, turn on **Sync handwriting between computers** under **Settings → General → Handwriting search** in the native desktop app. Run **Index now** once and let the updated tablet sync. The desktop generates recognition results. It can go offline once those results are synced. New or changed handwriting needs a fresh recognition pass. The tablet also picks up index changes between notebook revisions. Typed notes and PDF text can be searched without desktop OCR. Scanned images may have no searchable text.

1. Call `search_content` with `{"query":"induction assignment","match":"phrase","source":"handwriting","compact":true}`. Check the document title, sample excerpt, matching range, `partial` and warnings.
2. If the answer is a single group covering pages 41 through 47, pass its `id` and `page_range` directly to `export_pdf` with `{"id":"<returned id>","revision":"<revisions[id]>","page_range":"41-47"}`. The optional revision check stops a later tablet edit from silently changing which sheets you get.

Compact search groups matches by document and confidence. Each group reports `matched_pages`, `page_range` and one excerpt from the first matching page. Omit `compact` for individual excerpts. The limit counts matching pages in either format. For more results, pass `next_cursor` as `cursor` with the same query and filters. When a search reaches its scan budget, the next window can contain stronger matches.

The two calls work when matches establish the requested page set. A single heading does not tell you where an assignment ends. If only the title matches, inspect nearby pages or use a known length. You can omit both selection fields to export the whole book, use `"pages":[9,4,7]` for specific pages in that order or add `"context_pages":2` for two neighbors on each side. Overlaps appear once.

Return the `download_url` from `export_pdf` unchanged. The same URL appears in the PDF resource link and clickable text. Set `file_name` to name an excerpt without changing the notebook. For clients that can save embedded files, `"delivery":"inline"` returns the same PDF bytes without issuing a link.

Anyone with the temporary link can download the file for up to five minutes. A replaced share, expired access, disconnect, server restart or export eviction can end it sooner. Repeat `export_pdf` with the same selection and returned `revision` to renew the link. Keep `/mcp/exports/*` out of access logs and caches.

**If highlights cover writing or the PDF looks pixelated**, start a fresh export from the synced document. Older chats can contain JPEG previews with opaque highlights. A PDF assembled from those images cannot recover hidden ink. `read_pages` now reports the exact range and revision to use with `export_pdf`. Check the export's `source` field. With `synced_document`, the renderer uses the original page geometry and preserves vector strokes where supported. With `saved_images`, only the explicitly shared images are available.

## Shortcuts for searching and reading

| Request | How to use the tools |
| --- | --- |
| “Find all questions that mention the force diagram.” | Use `search_content` with `match` set to `keyword` for any term, `all` for all terms on one page, `phrase` for contiguous text within one paragraph and source, or `fuzzy` for one spelling edit in a 6–64-letter word. Filter with `id`, recursive `folder_id`, `kind`, `pages` or `page_range`. |
| “Read just my handwritten margin notes.” | Use `read_pages` with `mode: "ocr"` and `source: "handwriting"`. Both search and text reads support `handwriting` for synced recognition, `document` for typed and embedded text and `all` for both. The default is `all`. |
| “Which chapters have notes or unfinished tasks?” | Call `get_document_info` with the ID. It reports the last-opened sheet, marked page ranges, typed headings, checkbox counts and PDF bookmarks when available. Add `include_labels: true` to see printed PDF numbering. Continue with `start_page` set to `next_page` and the same range and revision. |
| “Export my marked-up lecture slides.” | Call `export_pdf` with `annotated_only: true`, optionally within a range. It checks native pen and highlight marks, captures, typed notes and PDF markup. Erased strokes can still count. It stops if it cannot check all selected sheets. Omit `context_pages` for this filter. |
| “Give me a short excerpt, then continue.” | In `read_pages` text mode, set `max_text_bytes` between 256 and 131072. Continue using `next_cursor` as `cursor` with the original selection. A long page can span multiple calls. After a share changes, restart from the reported page. |

Use one-based sheet numbers for every call, including when the PDF has printed labels. `read_pages` accepts `pages` or `page_range` such as `2-8,12`, optional `revision` and up to 10 `context_pages` on each side. Choose `mode` of `image`, `ocr` or `both` and an image `width` of 128–3072 pixels (default 1440). A text filter never hides part of a preview. Saved images keep their original resolution. Selected-page sharing gives the inspector catalog information only. Inspecting full annotations, expanding page selections and reading text require **All documents and pages**.

For newly rendered previews, width is a target. Each image is limited to 8 megapixels and 1 MiB, with 16 MiB of image data per call. If a large scan needs more compression, try fewer pages or use `export_pdf` for the original detail. A smaller selection can request a higher-quality version of a cached batch preview.

A phrase can span ordinary line breaks within a paragraph. A blank line or a change from printed PDF text to a typed note or synced handwriting starts a new paragraph. Use `match: "all"` for words anywhere on the same page.

Search scores describe how the words matched. Exact text scores 3, alternate OCR readings 2 and one-edit guesses 1. The desktop index supplies no probability that the recognition itself was correct. See the [performance report](MCP_PERFORMANCE.md) for measured timings and limits.

## Privacy

A PDF export retains original content where possible. Hidden layers can be turned back on, cropped regions may still exist and eraser masks can cover underlying strokes. Use a proper redaction tool before sharing sensitive material.

ChatGPT receives the information you share through the tools. The rmcsv server processes incoming uploads and notes in memory and encrypts them before queuing. With library access it can read the shared catalog and any selected images. Choosing **All documents and pages** also lets it process complete synced originals, native handwriting, synced recognition text and embedded images, including future changes. Only enable this on a host you trust. The browser encrypts the shared copy separately. The server caches shared document data, previews, extracted text and generated exports in memory for up to five minutes of use. The data volume stores ciphertext and a connection-specific permission key wrapped for the rotating OAuth tokens. The server gets no vault decryption key, private reader grant, tablet credentials or OpenAI API key.

The tablet checks the signed sync revision and verifies your sharing choice before publishing. A server update alone cannot enable automatic sharing. A manual snapshot stays as shared until you replace it, disconnect or access expires. Automatic shares update after a successful sync. Until then an older copy may still include an item you recently moved to Trash. Ask “@rmcsv check sync status” to see whether the catalog is current and whether initial preparation is still running. Disconnecting stops future access through rmcsv. It does not undo queued changes or erase information already in chats.

## Upgrading an existing connection

1. Update the server first. Keep the existing origin, volume, account and vault.
2. Update the tablet proxy to the same revision. Let it sync. An existing **All documents and pages** grant refreshes automatically. If an older proxy synced in the meantime and the inventory stays pending, open **Account menu → Manage ChatGPT → Recheck shared files** once.
3. For handwriting search, update every desktop with **Sync handwriting between computers** enabled. On one online computer, open **Settings → General → Handwriting search** and run **Index now**. Let it finish and allow the tablet to sync again. You can leave the existing index in place.
4. Refresh the tool list in ChatGPT. Check `get_sync_status`. With `inventory_pending`, the stored index count can include records still waiting for page order verification.

The updated readers correct page numbers in some notebooks with deleted or reordered sheets. For those books, an older desktop can replace the corrected index with an incompatible copy. If that happens, update it and repeat step 3. The tablet withholds mismatched handwriting to avoid attributing text to the wrong page. Ordinary notebooks can reuse their previous results.

## 1. Update the server and enable MCP

Use the public HTTPS origin of the combined rmcsv website and API. In your existing `services/rmcsv/.env` on the server, set the following value with your own hostname, without a path or trailing slash.

```dotenv
RMCSV_MCP_ORIGIN=https://notes.example.com
```

Keep the existing Compose project, volume and provisioning token. From `services/rmcsv` on the server, rebuild the combined service from this checkout.

```sh
docker compose up -d --build sync
```

The site, sync API, OAuth and MCP share port 8081. No tunnel, additional container or open port is needed.

- Route the whole hostname to rmcsv, preserving the public `Host`, `Authorization`, cookies and query string. Include `/mcp`, `/mcp/*`, `/.well-known/oauth-*` and the website at `/`. Allow at least 120 seconds for upload requests and 24 MiB request bodies for `/mcp/approve` and `/mcp/connection` when sharing pages. Allow up to 36 MiB for the tablet’s `/v2/vaults/{vault}/chatgpt` inventory and 1 MiB plus 28 bytes for individual encrypted chunks.
- Allow outbound HTTPS to `chatgpt.com` for [client metadata](https://chatgpt.com/oauth/client.json) and to subdomains of `oaiusercontent.com` for [temporary file downloads](https://developers.openai.com/plugins/reference#define-file-inputs). The downloader rejects redirects and other hosts.
- Keep authorization headers, cookies, query strings, request bodies and download links out of logs. Avoid caching OAuth and MCP responses.

Check discovery from outside your network. The first request should return JSON with your exact MCP URL as `resource`. The second should return HTTP 401 and a `WWW-Authenticate` header.

```sh
curl -fsS https://notes.example.com/.well-known/oauth-protected-resource/mcp
curl -i -X POST https://notes.example.com/mcp
```

## 2. Update the tablet proxy

Use the tablet proxy from the same revision as the server. Older proxies cannot open the expanded changes. For a new installation, follow the [setup and two-way sync guide](README.md#2-set-up-the-tablet) first.

For reMarkable 2, build the proxy from `services/rmcsv` or extract the matching `rmcsv-proxy-rm2-armv7.tar.gz` from the [client builds](../../.github/workflows/rmcsv-clients.yml).

```sh
mkdir -p bin/mcp
CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go build -trimpath -mod=readonly -o bin/mcp/rmcsv-proxy ./cmd/rmcsv-proxy
```

Copy the new binary to `~/rmcsv-proxy` on the tablet. If you previously used `activate`, close open notebooks and run the following on the tablet. This updates the running proxy and checks that the service starts.

```sh
chmod 700 ~/rmcsv-proxy
~/rmcsv-proxy activate
```

If you manage `serve` yourself, update that service's binary and restart it with its existing arguments. Backup-only `sync` and `watch` do not apply uploads.

## 3. Connect in ChatGPT

**Upgrading a PDF-only connection?** Your existing grant keeps its PDF-only permissions and original expiration. After deploying the new image and proxy, disconnect the old connection and reconnect in ChatGPT. Refresh the plugin’s tools. If the old scope is cached, recreate the custom MCP plugin with the same URL. Discovery should show `rmcsv:connect` in `scopes_supported`.

1. Open [ChatGPT Plugins](https://chatgpt.com/plugins) on the web and choose **+ → Add custom MCP server**. Your workspace must allow custom MCP servers.
2. Name it **rmcsv**. Choose **Server URL** and enter `https://notes.example.com/mcp` using your hostname. Choose **OAuth** with **Client ID Metadata Document (CIMD)** and leave static credentials empty. [OpenAI connection guide](https://developers.openai.com/api/docs/guides/custom-mcp-server)
3. Review the warning, choose **Create as a plugin** and install it. When prompted, sign in on your own rmcsv website.
4. Choose **30 days** (default), **90 days**, **365 days** or **Until disconnected**. The latter has no scheduled reconnection. Short-lived access tokens still refresh automatically.
5. For all 14 tools, enable search and organization. Choose **All documents and pages** and press **Share all documents and pages**. For narrower access, use **Catalog and selected pages** and press **Connect ChatGPT**. Approve in the same browser within ten minutes. Review the tools shown in ChatGPT.
6. Start a chat, select **@rmcsv**, attach a PDF or EPUB and ask it to send the file. For a simple test without an attachment, ask “@rmcsv save a note titled Weekend with a short packing list.”

## Manage the connection

- **Enable automatic sharing on a connected account.** Open **Account menu → Manage ChatGPT**. If search is already enabled, choose **All documents and pages** and confirm. The tablet picks up the choice through its existing sync connection. If you previously granted only uploads, reconnect in ChatGPT to enable search.
- **Recheck a stalled share.** Once the tablet has published its first full share, **Manage ChatGPT → Recheck shared files** requests another inventory check. It leaves your permissions and last verified copy in place. The tablet needs to be online to complete the check. Routine syncs refresh the share automatically.
- **Check the first transfer.** Ask “@rmcsv check sync status.” The browser publishes a catalog first. `catalog_current` can be true while `preparing_documents` is true and `available_documents` is zero. Keep the updated tablet online for this first transfer. Later refreshes leave the previous verified copy readable until replacement. If `inventory_pending` is true, the tablet needs to recheck the shared files even if the catalog is current. Watch `guidance` for the next step. During a transfer, `uploaded_chunks`, `uploaded_bytes` and `last_progress` report new uploads since publication or server restart. `ocr_pending` and `ocr_documents` concern handwriting availability separately.
- **Standalone builds.** The combined image includes the Node 24 renderer and the shared Rust matcher. For a manual installation run `pnpm build:renderer` in `site/`, then `rustc --edition=2024 -O search/main.rs -o site/renderer-dist/search` from `services/rmcsv/` on the target platform. Set `RMCSV_MCP_RENDERER_DIR` to the absolute directory containing `renderer-dist/` and its production `node_modules/`.
- **Page limits.** A render accepts up to 256 MiB of selected input files. One call can return 48 JPEGs within 16 MiB, up to 1 MiB each, or 128 KiB of text. PDF export accepts whole documents up to 64 MiB of output. It retains original PDF backgrounds and supported vector strokes. Complex artwork can use a raster overlay with a warning. The encrypted catalog and file index must fit in 16 MiB. Unconverted EPUBs use numbered text sections, up to 64 MiB compressed and 16 MiB of text resources.
- **Refresh and replace selected pages.** Refresh your rmcsv Library and open **Account menu → Manage ChatGPT**. Choose all the pages to keep sharing, then **Update catalog and pages**. With no pages selected, **Update catalog and clear pages** keeps the catalog searchable and removes all previously shared images. This works without a new sign-in to ChatGPT.
- **Revoke or change access.** Choose **Disconnect ChatGPT** there. Each library supports one connection. Reconnect to change permissions or duration, or after rotating vault keys. For a server-wide shutdown, disconnect first, clear `RMCSV_MCP_ORIGIN` and recreate the service.
- **Destinations.** Omit the folder for **My files**. Use exact existing folder names and capitalization such as `Work/Inbox`. Sync a new folder before sending items to it. Missing, trashed or ambiguous destinations can result in conflicts.
- **Queued for tablet sync.** On a connection with library access, keep the returned `change_id` and pass it to `get_sync_status`. A write can be `pending`, in `conflict` or `not_in_queue`. A dismissed change also leaves the queue. For a creation, check `expected_id` and `in_shared_catalog` after sync. For an edit, check the actual item. Pass its `edit_revision` from `search_library` or `list_folder` on the next edit to guard against a rename, move or favorite change. Check the website for pending changes or conflicts. Each successful creation adds a new copy. Check before retrying a timed-out request. If a generated PDF is unavailable to ChatGPT’s file tool, attach the PDF again.
