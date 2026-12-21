# Send a PDF from ChatGPT to your reMarkable

Attach a PDF and ask **“@rmcsv send this to my reMarkable in Work/Inbox.”** Your rmcsv server handles the upload. Your computer can be off. The tablet picks up the PDF on its next two-way sync.

**Privacy.** ChatGPT has the PDF you select. Your rmcsv server receives a temporary download link and processes that PDF, title and destination in plaintext in memory. It encrypts the PDF and preview before writing to the existing change queue. Only enable this feature on a server you trust. The connector receives a public upload key. It needs no reader grant, vault decryption key, tablet credentials or OpenAI API key. Its only tool is `upload_pdf`. It cannot browse, read, edit or delete existing documents.

## 1. Update the tablet proxy

Use the server and tablet proxy from the same revision. Older proxies cannot open these uploads. Keep your existing account and vault. For a new installation, follow the [setup and two-way sync guide](README.md#2-set-up-the-tablet) first.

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

- Route the whole hostname to rmcsv, preserving the public `Host`, `Authorization`, cookies and query string. Include `/mcp`, `/mcp/*`, `/.well-known/oauth-*` and the website at `/`. Allow at least 120 seconds for upload requests.
- Allow outbound HTTPS to `chatgpt.com` for [client metadata](https://chatgpt.com/oauth/client.json) and to subdomains of `oaiusercontent.com` for [temporary file downloads](https://developers.openai.com/plugins/reference#define-file-inputs). The downloader rejects redirects and other hosts.
- Keep authorization headers, cookies, query strings, request bodies and download links out of logs. Avoid caching OAuth and MCP responses.

Check discovery from outside your network. The first request should return JSON with your exact MCP URL as `resource`. The second should return HTTP 401 and a `WWW-Authenticate` header.

```sh
curl -fsS https://notes.example.com/.well-known/oauth-protected-resource/mcp
curl -i -X POST https://notes.example.com/mcp
```

## 3. Connect once in ChatGPT

1. Open [ChatGPT Plugins](https://chatgpt.com/plugins) on the web and choose **+ → Add custom MCP server**. Your workspace must allow custom MCP servers.
2. Name it **rmcsv** and use **Server URL** with `https://notes.example.com/mcp`. Choose **OAuth** with **Client ID Metadata Document (CIMD)**. Leave static credentials empty. The server supports the public client with PKCE.
3. Review the warning, choose **Create as a plugin** and install it. When prompted, sign in on your rmcsv website and choose **Allow PDF uploads**. Verify that only `upload_pdf` is listed. [OpenAI connection guide](https://developers.openai.com/api/docs/guides/custom-mcp-server)
4. In a chat, select **@rmcsv**, attach one PDF up to 64 MiB and ask it to send the file. If a generated PDF is unavailable to the tool, attach the PDF again.

## What happens next

- **Destination.** Omit the folder for **My files**. Use the exact existing folder names and capitalization, e.g. `Work/Inbox`. You can also ask for a different document title.
- **Queued for tablet sync.** Open the rmcsv website to preview the pending PDF. The tablet checks the folder against the signed library when it syncs. Missing, trashed or ambiguous destinations can produce a conflict. Older desktop clients may only show the document after the tablet syncs.
- **Retries.** Each successful call adds a new copy. Check the website before retrying a timed-out request.
- **Access.** Each library can have one ChatGPT connection at a time. Reconnecting replaces the previous connection. Reconnect after 30 days or after rotating vault keys.
- **Disconnect.** In the rmcsv website, open the Library account menu and choose **Disconnect ChatGPT**. This revokes future uploads. Already queued files stay in the queue. To turn off the endpoint for everyone, clear `RMCSV_MCP_ORIGIN` and recreate the service.
