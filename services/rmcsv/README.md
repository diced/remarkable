# rmcsv

**reMarkable Cloud Sync Viewer** backs up My files to an end-to-end encrypted relay. Your reMarkable publishes each revision. Sign in to the reader website to open the latest backup, even while the tablet sleeps.

## Set up your tablet

1. From a successful **Build rmcsv clients** run under GitHub Actions, download the `rmcsv-proxy-rm2-armv7.tar.gz` artifact. Extract `rmcsv-proxy`, copy it into the tablet’s home directory and run `chmod 700 ~/rmcsv-proxy`. Close the current notebook, allow space for one full copy and run `~/rmcsv-proxy setup` in the tablet terminal. [Build workflow](../../.github/workflows/rmcsv-clients.yml)
2. Enter the relay URL and the administrator’s provisioning token. Setup verifies a copy of My files and asks before publishing it. The count includes native page files, thumbnails, folders and Trash.
3. Choose a username and a strong password of at least 16 characters. Enter them at the same URL in your browser. A new browser can sign in without the tablet present. On a shared computer, use **Sign out** when finished.

If you set a website password before usernames were introduced, run `rmcsv-proxy account --username YOUR_NAME` once on that tablet. It keeps the current password.

## Use the website

| Open | What you can do |
| --- | --- |
| Library | Browse and search My files, Favorites and Trash. Upload a PDF, EPUB or native `.rmdoc`, create folders, rename, move, favorite, trash or restore items. |
| Reader | Scroll through native ink, captured images and original PDF pages. Use the thumbnail rail to jump, zoom for detail, or collect sheets from several notebooks. A paginated EPUB needs the tablet’s converted PDF. |
| Export | Select sheets, enter page ranges, or find annotated pages and their neighbors. Download a combined PDF, individual PDFs in a ZIP, PNGs, SVGs, or the original file. |
| PDF tools | Arrange or merge sheets, crop margins, split spreads, interleave scans, or insert note paper. Download the result or submit it to your tablet as a new PDF. Cropping changes the visible page bounds and retains the underlying content. |
| Screen Share | Open the viewer and run `~/rmcsv-proxy screen` on the tablet. Stop with Ctrl-C. This uses the XOVI message broker and rm-shot to send encrypted screen captures. |

**Approve website changes.** Uploads (up to 64 MiB each) and edits go into an encrypted inbox. Run `~/rmcsv-proxy changes` on the tablet to see the requests. To apply one, save your notebook and manually stop xochitl, then run `~/rmcsv-proxy approve --id ID`. Start xochitl again and run `~/rmcsv-proxy sync` or let `watch` publish the result. Use `~/rmcsv-proxy reject --id ID` to discard a request. Reading and exporting an existing backup work while the tablet is offline.

## Host rmcsv

One service serves the reader at `/` and the storage API at `/v2/` on port **8081**. Forward your HTTPS hostname to that port and use the same public URL on the tablet and in your browser. The image is `ghcr.io/diced/rmcsv:latest` for Linux AMD64 and ARM64.

From `services/rmcsv/`, create a provisioning token once for a new installation, then start the published image.

```sh
install -d -m 700 secrets
(umask 077 && set -C && openssl rand -hex 32 > secrets/provision.token) && chmod 0444 secrets/provision.token
docker compose up -d --pull always --no-build
```

For a local source build, use `docker compose up -d --build`. Compose binds to loopback by default. You can open `http://127.0.0.1:8081/` on the host. The tablet needs a reachable HTTPS address. [Configuration example](.env.example)

**Upgrading from the two-service deployment.** Keep the existing relay URL, provisioning token, and `vault-v2` volume. Route the whole hostname to port 8081 and run `docker compose up -d --pull always --no-build --remove-orphans` to retire the old reader container. Open the relay URL and sign in with your existing username and password. A change of website hostname can require enrolling a new passkey.

The tablet encrypts files before upload and the browser decrypts them locally. The host also delivers the code that handles your password, so anyone who can replace that code is trusted when you sign in.

## Back up and recover

| Task | Command on the tablet |
| --- | --- |
| Publish changes | `rmcsv-proxy sync` for one backup, or `rmcsv-proxy watch` to check every five minutes while running. |
| Approve intentional removals | `rmcsv-proxy capture --dest DIR`. Review this new directory, then run `rmcsv-proxy publish --source DIR --remove-list FILE`. The JSON list must name every missing relative path exactly. |
| Replace a forgotten password | `rmcsv-proxy setup`. Previously issued readers can still decrypt revisions from the same encryption period. |
| Revoke future access | `rmcsv-proxy rotate`, then `rmcsv-proxy setup`. Publish the new snapshot and choose a new password. Retained web readers can sign in again at the same address. Renew native readers with a fresh grant. Confirming reuse of the old password grants its holders access again. |
| Create a writer recovery kit | `rmcsv-proxy recovery-export --secret-file KEY --bundle-file BUNDLE`. Store the secret separately from the encrypted bundle and back up the relay volume. Export a fresh kit after the first published backup and after each key rotation. A kit made before the first backup contains only the writer identity. |
| Recover a lost writer | Take the old writer permanently offline. Use `rmcsv-proxy recovery-import --old-tablet-fenced --secret-file KEY --bundle-file BUNDLE` in a fresh identity directory, then `rmcsv-proxy recovery-verify --old-tablet-fenced` there. Both commands accept `--state-dir DIR`. |

**Restore a full snapshot.** On a trusted computer run `rmcsv-reader init`. Verify its public key on the tablet and run `rmcsv-proxy enroll --reader-key PUBLIC_KEY --grant-file reader.grant`. Transfer the grant to the computer, independently verify the tablet’s vault ID, then run `rmcsv-reader accept --grant-file reader.grant --vault VAULT_ID` and `rmcsv-reader restore --dest NEW_DIR`. Add `--revision N` for a snapshot whose key the reader holds. The destination appears after verification. A forced stop can leave a private `.rmcsv-restore-incomplete-*` directory beside it. Retry the restore into a new destination before discarding leftover files.

**Moving from v1.** Preserve the old volume and key offline, keep an independent native backup, and reconcile cloud-only documents before creating the new vault on a fresh volume.

## Development

Build the publisher and native reader from this directory with Go 1.26.10+.

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go build -o bin/rmcsv-proxy ./cmd/rmcsv-proxy
go build -o bin/rmcsv-reader ./cmd/rmcsv-reader
```

The React and TypeScript reader lives in `site/`. Browser rendering, export, page assembly and screen viewing live in `src/render/`, `src/export/`, `src/pdf-tools/` and `src/screen/`.

Run `pnpm install --frozen-lockfile` from `site/` before using these commands.

| Command | Purpose |
| --- | --- |
| `pnpm dev` | Start Vite with Fast Refresh. |
| `pnpm lint` / `pnpm fmt` | Lint with Oxlint or format with Oxfmt. CI checks formatting with `pnpm fmt:check`. |
| `pnpm build` / `pnpm preview` | Type-check and build `dist/`, or serve the built site locally. |

To run the combined service outside Docker, build the site first, then set `RMCSV_SITE_DIR` to the built `site/dist` directory, `RMCSV_DATA` to your data directory, and `RMCSV_PROVISION_FILE` to your token file when running `go run ./cmd/rmcsv`.

If you already serve the reader as a separate static site, set its `config.json` to `{"relay":"https://notes.example.com"}` and set `RMCSV_READER_ORIGIN` on the service to that website’s exact origin.
