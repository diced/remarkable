# rmcsv

**reMarkable Cloud Sync Viewer** lets you keep writing in the stock notebook app and read, export or organize your files from a browser. Once synced, your notebooks are available even when the tablet is asleep.

Your tablet encrypts the files and your browser decrypts them. The server stores encrypted data and delivers the sign-in page, so use a host you trust.

## 1. Run rmcsv with Docker

Use the included [Docker Compose file](compose.yaml) to run the website and sync API together.

1. Save a new token from `openssl rand -hex 32` in `secrets/provision.token`. The container must be able to read it.
2. Run `docker compose up -d --no-build` from this directory.
3. Point your HTTPS reverse proxy at `127.0.0.1:8081`.

## 2. Set up the tablet

| Tablet | Proxy archive | Verified on hardware |
| --- | --- | --- |
| reMarkable 1 and 2 | `rmcsv-proxy-rm2-armv7.tar.gz` | reMarkable 2 on firmware 3.29.2.1 only |
| Paper Pro, Paper Pro Move and Paper Pure | `rmcsv-proxy-paper-arm64.tar.gz` | Awaiting device verification |

On the Paper models, SSH requires Developer Mode. Enabling it factory-resets the tablet, so back up local files first. [reMarkable’s Developer Mode guide](https://support.remarkable.com/s/article/Developer-mode)

1. Download the archive for your model, extract `rmcsv-proxy` and copy it to the tablet’s home directory. [GitHub Actions downloads](https://github.com/diced/remarkable/actions/workflows/rmcsv-clients.yml)
2. Close your notebook and leave room for one copy of **My files**. Run these commands in the tablet terminal.

   ```sh
   chmod 700 ~/rmcsv-proxy
   ~/rmcsv-proxy setup
   ```

3. Enter the HTTPS address and the token from the server’s `secrets/provision.token`. Review the verified copy of **My files**, then confirm the upload. The count includes pages and attachments.
4. Choose a username and a password of at least 16 characters. **Open the same HTTPS address in your browser** and sign in with those credentials.

## 3. Enable ongoing sync

`setup` uploads the first backup. For two-way sync, choose the option that matches your tablet.

<details>
<summary>I already use the standard rmfakecloud proxy</summary>

Bring any cloud-only documents onto the tablet and stop any `rmcsv-proxy watch` process. Then activate rmcsv on the tablet.

```sh
~/rmcsv-proxy activate
```

This reuses your routing, trusted certificate and paired account. Sync starts automatically after reboot. To restore the previous proxy, run `~/rmcsv-proxy deactivate`.

</details>

<details>
<summary>I have a fresh tablet or manage my own proxy service</summary>

Route the native cloud hostnames to loopback and install a trusted certificate covering them. Run the following command through the tablet’s service manager using your hostname and certificate paths. [Routing and certificate reference](https://github.com/ddvk/rmfakecloud/blob/962a73be4f7ad54aa0818987be34010c252a4753/docs/remarkable/setup.md#manual)

```sh
~/rmcsv-proxy serve --listen 127.0.0.1:443 --native-host HOST --tls-cert CHAIN --tls-key KEY
```

For an unpaired tablet, run `~/rmcsv-proxy native-code` and enter the code under **Settings → Account**.

</details>

To check two-way sync, make a small edit with the tablet on Wi-Fi. After it syncs, refresh the website and open the notebook to see the edit.

**Only want backups?** Run `~/rmcsv-proxy sync` for one snapshot, or `~/rmcsv-proxy watch` to check every five minutes while it runs.

## In the browser

| Task | Where to go |
| --- | --- |
| Upload or organize files | **Library** supports search, folders, favorites and Trash. Upload a PDF, EPUB or `.rmdoc` up to 64 MiB. Changes reach an offline tablet when it reconnects. |
| Read or export a notebook | **Reader** shows handwriting, captures and original PDFs. Export selected pages as PDF, PNG or SVG, or download the original or a `.rmdoc`. |
| Create a new PDF | **PDF tools** can merge, reorder, crop and split pages. Download the result or send it to the tablet. The output preserves default layer visibility but omits alternate layer configurations and flattens the layer list. Cropped and hidden content remains in the file. |
| Share your tablet screen | Tap **Quick Settings → Screen Share** on the tablet and open **Screen Share** on the signed-in website, in either order. Tap the tablet control again to stop. Update the server image and tablet proxy together. |

Screen Share uses the tablet’s native pen and display updates. The website shows **Live · WebRTC** when it connects to the tablet over WebRTC. If that connection fails, **Live · encrypted relay** forwards the same updates through the rmcsv server. Both paths are end-to-end encrypted. You can optionally set `ICE_SERVERS` to a JSON array of STUN/TURN servers for WebRTC.

## ChatGPT

[Connect ChatGPT to rmcsv](CHATGPT.md) to send PDFs and EPUBs, save text notes and create folders. You can search handwriting, typed notes and PDFs, export page ranges as PDFs, and allow renaming, moving and favoriting. Choose selected pages or all current and future synced documents. Handwriting search uses the native app’s opt-in synced index. The tablet can update the share on sync without a browser or desktop. The server can read uploads and explicitly shared information. Sharing works from the last prepared copy while your tablet sleeps. [Existing connections](CHATGPT.md#upgrading-an-existing-connection) keep their permissions and expiration when you update the server, proxy and desktop.

## Mac and Windows

Update the server before the [desktop app](../../apps/rmcsv-native/README.md). Keep the existing v2 volume, URL and accounts. These features need no tablet update.

- **Live updates** follow new revisions and pending edits. Allow requests to wait 50 seconds through the reverse proxy.
- **Handwriting sync** is opt-in. Computers recognize pages and encrypt results locally. The server stores opaque document handles, version tags and padded records. It can observe transfer sizes and timing. The shared cache allows 1 GiB per library, 16,384 records and 32 MiB per record.
- **Storage** counts encrypted objects, signed revisions, queued changes, previews and synced handwriting. Totals exclude credentials, staging files and filesystem overhead.

## Backups and recovery

Back up the server’s `vault-v2` volume. On the tablet, create a recovery kit after your first backup and each key rotation. Store the secret separately from the encrypted bundle.

```sh
~/rmcsv-proxy recovery-export --secret-file KEY --bundle-file BUNDLE
```

<details>
<summary>Restore My files to a computer</summary>

1. Get the `rmcsv-reader` artifact for your computer from the [client builds](https://github.com/diced/remarkable/actions/workflows/rmcsv-clients.yml). Extract it, run `rmcsv-reader init`, and verify its public key on the tablet.
2. On the tablet, run `~/rmcsv-proxy enroll --reader-key PUBLIC_KEY --grant-file reader.grant`. Transfer the grant to the computer and independently confirm the tablet’s vault ID.
3. On the computer, accept the grant and restore into a new directory.

   ```sh
   rmcsv-reader accept --grant-file reader.grant --vault VAULT_ID
   rmcsv-reader restore --dest NEW_DIR
   ```

Add `--revision N` to restore an older snapshot whose key the reader holds.

</details>

<details>
<summary>Recover a lost tablet or replace a password</summary>

**Lost tablet.** Take the old writer permanently offline. On its replacement, import and verify the recovery kit in a fresh identity directory.

```sh
~/rmcsv-proxy recovery-import --state-dir NEW_DIR --old-tablet-fenced --secret-file KEY --bundle-file BUNDLE
~/rmcsv-proxy recovery-verify --state-dir NEW_DIR --old-tablet-fenced
```

**Forgotten password.** Run `~/rmcsv-proxy setup` on the original tablet. Previously enrolled readers keep their existing keys. To revoke access to future backups, run `~/rmcsv-proxy rotate`, then `~/rmcsv-proxy setup` and choose a new password. Renew grants for trusted native readers.

</details>

<details>
<summary>Upgrade an older installation</summary>

- **Two containers.** Keep the URL, token and `vault-v2` volume. Route the entire hostname to port 8081 and run `docker compose up -d --pull always --no-build --remove-orphans`.
- **Password without a username.** Run `~/rmcsv-proxy account --username YOUR_NAME` on the tablet to keep your password.
- **v1 storage.** Keep the old volume and key offline. Make a separate backup and bring cloud-only documents onto the tablet before creating a new vault on a fresh volume.

</details>

## Development

Run `docker compose up -d --build` here to build the combined service. For the web UI, run `pnpm install --frozen-lockfile` and `pnpm dev` in `site/`. The [client build workflow](../../.github/workflows/rmcsv-clients.yml) shows how to build the Go binaries. See [tablet commands](cmd/rmcsv-proxy/main.go) for manual snapshots and removal lists.
