# Connect ChatGPT to rmcsv

**“@rmcsv find the handwritten assignment about induction and export those seven pages as a PDF.”**

Your rmcsv server hosts the tools at `/mcp`. Your computer can be off. ChatGPT can use the last shared copy while your tablet sleeps. Choose **All documents and pages** once to include future synced documents automatically. The tablet applies queued changes during two-way sync.

## Choose what to share

| Permission | Tools | Example |
| --- | --- | --- |
| Create new items | `upload_pdf`, `upload_epub`, `create_note`, `create_folder` | “Save this answer as a note called Packing list.” |
| Search and read shared pages | `search_library`, `list_folder`, `read_pages`, `export_pdf`, `get_sync_status` | “Show my favorite notebooks. Which ones have pages I can summarize?” |
| Search document contents with All enabled | `search_content` | “Find the handwritten assignment on induction.” |
| Organize existing items | `rename_item`, `move_item`, `set_favorite` | “Move the 2025 handbook to Archive.” |

Every new connection can create items. Search and organization have separate opt-in controls. Organization requires search. There is no delete tool.

- **Create** allows one PDF or EPUB per call, up to 64 MiB, plus new folders and text notes. Notes are reflowable EPUBs with up to 32 KiB of plain text. You can annotate them on the tablet. Their text is read-only.
- **Search** shares a copy of signed titles, folder paths, IDs, types, favorites and modification dates, excluding Trash and pending changes. Search matches titles and paths. Sync status reports the signed revision, queue counts and whether the shared catalog is current.
- **All documents and pages** automatically includes current and future synced notebooks, PDFs, EPUBs, annotations, page assets and synced recognition text outside Trash. Bring the updated tablet online once. It publishes a separate encrypted copy and reuses unchanged files on later syncs. The server renders only when asked, even with your browser closed. The 60-page selection limit does not apply. Allow space for a second copy of the shared documents and time for the first transfer.
- **Catalog and selected pages** lets you share titles alone or add specific page images. Select a document before entering a page range or choosing **All pages** for that document. Choose up to 60 pages, limited to 1 MiB per image and 16 MiB total including the catalog and encoded pages. **Refresh automatically when my tablet syncs** keeps the catalog current and tracks the selected native page IDs through reordering. A fresh tablet preview can replace an edited page at lower resolution. When a preview is unavailable the last image retains its capture date. New pages require a new selection.
- **Organize** allows moves, renames and favorite changes. The tablet verifies permission and checks each change against the signed revision you shared. Changes to the same item can conflict. Wait until the tablet syncs and the catalog is current before making another edit to that item.

## Find and export an assignment

For handwriting, turn on **Sync handwriting between computers** under **Settings → General → Handwriting search** in the native desktop app. Run **Index now** once and let the updated tablet sync. The desktop generates recognition results. It can go offline once those results are synced. New or changed handwriting needs a fresh recognition pass. The tablet also picks up index changes between notebook revisions. Typed notes and PDF text can be searched without desktop OCR. Scanned images may have no searchable text.

1. Call `search_content` with `{"query":"induction assignment","match":"phrase"}`. The result identifies each matching document and page with a short excerpt. Use `keyword` for any term, `all` for all terms on the same page or `fuzzy` for one spelling edit in a 6–64-letter word. Match scores rank exact text (3), alternate OCR readings (2), and one-edit guesses (1). The native index supplies no recognition probabilities. Optional filters include `id`, recursive `folder_id`, `kind`, `pages` and `page_range`. Check warnings and continue with `cursor` from `next_cursor` when present.
2. Pass the returned ID and pages directly to `export_pdf`, for example `{"id":"<returned id>","page_range":"41-47"}`. Omit both selection fields for an entire document. Use `"pages":[9,4,7]` for individual pages in that order. Match results identify pages containing the terms. If the assignment title occurs just once, confirm where the assignment ends before assuming a range.

The default response includes a PDF resource link and a clickable HTTPS link. Anyone with that temporary link can download the file for up to five minutes. A replaced share, expired access, disconnect, server restart or export eviction can end it sooner. Keep `/mcp/exports/*` out of access logs and caches. Use `"delivery":"inline"` with clients that can save an embedded MCP PDF resource without using a link. Selected-page connections can export only the saved images they explicitly shared.

For inspection, `read_pages` still accepts `id` and `pages`. It also accepts `page_range` such as `2-8,12`, `mode` set to `image`, `ocr` or `both`, and an image `width` of 128–3072 pixels (default 1440). Saved images keep their original resolution. Text mode returns available recognized, typed and embedded text. It does not run a new recognition pass. See the [performance report](MCP_PERFORMANCE.md) for timings and limits.

## Privacy

ChatGPT receives the information you share through the tools. The rmcsv server processes incoming uploads and notes in memory and encrypts them before queuing. With library access it can read the shared catalog and any selected images. Choosing **All documents and pages** also lets it process complete synced originals, native handwriting, synced recognition text and embedded images, including future changes. Only enable this on a host you trust. The browser encrypts the shared copy separately. The server caches shared document data, previews, extracted text and generated exports in memory for up to five minutes of use. The data volume stores ciphertext and a connection-specific permission key wrapped for the rotating OAuth tokens. The server gets no vault decryption key, private reader grant, tablet credentials or OpenAI API key.

The tablet checks the signed sync revision and verifies your sharing choice before publishing. A server update alone cannot enable automatic sharing. A manual snapshot stays as shared until you replace it, disconnect or access expires. Automatic shares update after a successful sync. Until then an older copy may still include an item you recently moved to Trash. Ask “@rmcsv check sync status” to see whether the catalog is current and whether initial preparation is still running. Disconnecting stops future access through rmcsv. It does not undo queued changes or erase information already in chats.

## 1. Update the tablet proxy

Use the server and tablet proxy from the same revision. For an existing installation, deploy the server first, then the proxy. Refresh the ChatGPT tool list. If an older proxy synced between the two updates, confirm **All documents and pages** again under **Manage ChatGPT** to request a refresh. Older proxies cannot open the expanded changes. Keep your existing account and vault. For a new installation, follow the [setup and two-way sync guide](README.md#2-set-up-the-tablet) first.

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

## 2. Enable MCP on the existing server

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

## 3. Connect in ChatGPT

**Upgrading a PDF-only connection?** Your existing grant keeps its PDF-only permissions and original expiration. After deploying the new image and proxy, disconnect the old connection and reconnect in ChatGPT. Refresh the plugin’s tools. If the old scope is cached, recreate the custom MCP plugin with the same URL. Discovery should show `rmcsv:connect` in `scopes_supported`.

1. Open [ChatGPT Plugins](https://chatgpt.com/plugins) on the web and choose **+ → Add custom MCP server**. Your workspace must allow custom MCP servers.
2. Name it **rmcsv**. Choose **Server URL** and enter `https://notes.example.com/mcp` using your hostname. Choose **OAuth** with **Client ID Metadata Document (CIMD)** and leave static credentials empty. [OpenAI connection guide](https://developers.openai.com/api/docs/guides/custom-mcp-server)
3. Review the warning, choose **Create as a plugin** and install it. When prompted, sign in on your own rmcsv website.
4. Choose **30 days** (default), **90 days**, **365 days** or **Until disconnected**. The latter has no scheduled reconnection. Short-lived access tokens still refresh automatically.
5. For all 13 tools, enable search and organization. Choose **All documents and pages** and press **Share all documents and pages**. For narrower access, use **Catalog and selected pages** and press **Connect ChatGPT**. Approve in the same browser within ten minutes. Review the tools shown in ChatGPT.
6. Start a chat, select **@rmcsv**, attach a PDF or EPUB and ask it to send the file. For a simple test without an attachment, ask “@rmcsv save a note titled Weekend with a short packing list.”

## Manage the connection

- **Enable automatic sharing on a connected account.** Open **Account menu → Manage ChatGPT**. If search is already enabled, choose **All documents and pages** and confirm. The tablet picks up the choice through its existing sync connection. If you previously granted only uploads, reconnect in ChatGPT to enable search.
- **Check the first transfer.** Ask “@rmcsv check sync status.” The browser publishes a catalog first. `catalog_current` can be true while `preparing_documents` is true and `available_documents` is zero. Keep the updated tablet online for this first transfer. Later refreshes leave the previous verified copy readable until replacement. During a transfer, `uploaded_chunks`, `uploaded_bytes` and `last_progress` report new uploads since publication or server restart. `ocr_pending` and `ocr_documents` concern handwriting availability separately.
- **Standalone builds.** The combined image includes the Node 24 renderer and the shared Rust matcher. For a manual installation run `pnpm build:renderer` in `site/`, then `rustc --edition=2024 -O search/main.rs -o site/renderer-dist/search` from `services/rmcsv/` on the target platform. Set `RMCSV_MCP_RENDERER_DIR` to the absolute directory containing `renderer-dist/` and its production `node_modules/`.
- **Page limits.** A render accepts up to 256 MiB of selected input files. One call can return 48 JPEGs within 16 MiB, up to 1 MiB each, or 128 KiB of text. PDF export accepts whole documents up to 64 MiB of output. It retains original PDF backgrounds and supported vector strokes. Complex artwork can use a raster overlay with a warning. The encrypted catalog and file index must fit in 16 MiB. Unconverted EPUBs use numbered text sections, up to 64 MiB compressed and 16 MiB of text resources.
- **Refresh and replace selected pages.** Refresh your rmcsv Library and open **Account menu → Manage ChatGPT**. Choose all the pages to keep sharing, then **Update catalog and pages**. With no pages selected, **Update catalog and clear pages** keeps the catalog searchable and removes all previously shared images. This works without a new sign-in to ChatGPT.
- **Revoke or change access.** Choose **Disconnect ChatGPT** there. Each library supports one connection. Reconnect to change permissions or duration, or after rotating vault keys. For a server-wide shutdown, disconnect first, clear `RMCSV_MCP_ORIGIN` and recreate the service.
- **Destinations.** Omit the folder for **My files**. Use exact existing folder names and capitalization such as `Work/Inbox`. Sync a new folder before sending items to it. Missing, trashed or ambiguous destinations can result in conflicts.
- **Queued for tablet sync.** Check the website for pending changes or conflicts. Each successful creation adds a new copy. Check before retrying a timed-out request. If a generated PDF is unavailable to ChatGPT’s file tool, attach the PDF again.
