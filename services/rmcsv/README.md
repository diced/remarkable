# rmcsv

**reMarkable Cloud Sync Viewer** backs up My files to an end-to-end encrypted relay. Your reMarkable publishes each revision. Sign in to the reader website to open the latest backup, even while the tablet sleeps.

## Set up your tablet

1. From a successful **Build rmcsv clients** run under GitHub Actions, download the `rmcsv-proxy-rm2-armv7.tar.gz` artifact. Extract `rmcsv-proxy`, copy it into the tablet’s home directory and run `chmod 700 ~/rmcsv-proxy`. Close the current notebook, allow space for one full copy and run `~/rmcsv-proxy setup` in the tablet terminal. [Build workflow](../../.github/workflows/rmcsv-clients.yml)
2. Enter the relay URL and the administrator’s provisioning token. Setup verifies a copy of My files and asks before publishing it. The count includes native page files, thumbnails, folders and Trash.
3. Choose a username and a strong password of at least 16 characters. Enter them at the reader’s ordinary website address. A new browser can sign in without the tablet present. On a shared computer, use **Sign out** when finished.

If you set a website password before usernames were introduced, run `rmcsv-proxy account --username YOUR_NAME` once on that tablet. It keeps the current password.

## Read and download

| In the website | What you get |
| --- | --- |
| Library, Favorites and Trash | Browse folders, search names and filter by document type. |
| Open a document | Saved page thumbnails in notebook order, where available. |
| Download .rmdoc | An editable native document, including its annotations and page assets. |
| Original PDF or EPUB | The original imported file. |

Web access is read-only, with a 256 MiB download limit per document. For a full restore, use the native reader below.

## Host the relay and website

The Compose project runs from `services/rmcsv/`. For a new deployment, create a provisioning token once and share it privately with the tablet owner.

```sh
install -d -m 700 secrets
(umask 077 && set -C && openssl rand -hex 32 > secrets/provision.token) && chmod 0444 secrets/provision.token
docker compose up -d --build
```

| Service | Configuration |
| --- | --- |
| Storage relay | Forward HTTPS requests through a reverse proxy to the relay’s loopback port (default 8081). Set `RMCSV_READER_ORIGIN` to the exact reader origin. The storage image is `ghcr.io/diced/rmcsv:latest` for Linux AMD64 and ARM64. |
| Reader website | Serve the contents of the `rmcsv-reader-site.zip` build artifact or your local `site/dist/` from a separately administered HTTPS origin. Point it to the public relay using `RMCSV_PUBLIC_RELAY` in the reader container or a static `config.json` containing `{"relay":"https://notes.example.com"}`. The code served from this origin handles passwords and decrypted documents. |

See the [configuration example](.env.example) and [reader build](../../.github/workflows/rmcsv-clients.yml). On the tablet, `rmcsv-proxy setup --reader-site https://reader.example.net` saves the reader address for future use. Stock reMarkable cloud sync runs independently. Check its destination if migrating from another service.

To update an existing installation, run `docker compose up -d --build` with the same volumes. Deploy the matching reader assets at the existing website origin. On the tablet, finish any active backup and stop the watcher before replacing `~/rmcsv-proxy`. Restart the watcher if you use it.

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

The React and TypeScript reader lives in `site/`. Under `src/`, `auth/`, `library/`, and `viewer/` each contain their UI and styles. Navigation lives in `app/` and the encrypted relay protocol lives in `protocol/`.

Run `pnpm install --frozen-lockfile` from `site/` before using these commands.

| Command | Purpose |
| --- | --- |
| `pnpm dev` | Start Vite with Fast Refresh. |
| `pnpm lint` / `pnpm fmt` | Lint with Oxlint or format with Oxfmt. CI checks formatting with `pnpm fmt:check`. |
| `pnpm build` / `pnpm preview` | Type-check and build `dist/`, or serve the built site locally. |

For a standalone deployment, place the public `config.json` alongside the built `index.html`. Use the same reader origin when upgrading to preserve browser sign-ins.
