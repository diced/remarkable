# Working on the reMarkable projects

## Where changes belong

| Directory | Responsibility |
| --- | --- |
| `apps/rmcsv-native/` | GPUI desktop app. Universal Clipboard uses the AppKit host in `macos/` and the Windows tray helper in `windows/`. |
| `extensions/clipboard/` | Go desktop helper in `cmd/rmcsv-link/`, shared TLS in `internal/transport/`, relay in `tablet/daemon/`, Qt bridge and firmware patches in `tablet/native/` and `tablet/ui/`. |
| `extensions/saved-tools/` | Native pen slots, preset storage and the notebook toolbar patch. |
| `extensions/share-menu/` | Notebook Share menu. Uses Universal Clipboard’s page capture bridge and retains the firmware Screen Share provider. |
| `extensions/tailscale/` | Quick Settings tile, peer details and the Vellum Tailscale LocalAPI client. |
| `services/rmcsv/` | End-to-end encrypted native cloud sync and backup. Run Go and Compose here. Only the tablet publisher signs new heads. The same process serves ciphertext under `/v2/` and the bundled website at `/`. The web reader opens the latest snapshot with a username and password. The optional native reader accepts a tablet-signed grant. The release image is `ghcr.io/diced/rmcsv:latest` for Linux AMD64 and ARM64. [Service guide](services/rmcsv/README.md) |
| `tools/` | Shared ARM Qt builder, tablet archive and manifest helpers, and physical-screen utilities. |

Give each new extension its own source, build script and short README under `extensions/<name>/`. Add a row to the root README. Edit source files in the extension. The `build/`, `.build/`, `bin/` and `obj/` directories are generated.

## Firmware and UI

- The supported target is reMarkable 2, ARMv7 hard-float, firmware **3.29.2.1**, Qt **6.10.3**. The expected xochitl SHA-256 is `dec257e07b443685a612a058119a88ede6dcba5365b81e265180785851ada6cc`. The shared installer check and read-only model report live in `tools/tablet_compat.py`. Recheck actual resources, signatures and build ID before porting a native hook.
- A bad toolbar component can prevent the main window from loading. Anchor QMD changes to specific firmware tokens. Inspect the emitted QML with the installed patches applied in both orders. Supply required toolbar properties when a Loader creates its component. Desktop Qt may provide attached objects missing from the tablet, including `Accessible` in the writing toolbar.
- Saved Tools identifies pens by stable slot IDs. Pens with identical settings can be edited independently. The native store supplies the five-slot limit to QML. Preserve legacy preset migration, the per-file lock and atomic writes when changing the store.
- Tailscale uses `/run/tailscale/tailscaled.sock`. Fetch the summary while Quick Settings is visible and the peer list only in the details panel. Keep Vellum’s existing login and preferences.

## Clipboard changes

- The rmcsv desktop app uses its bundled `rmcsv-link` over a private LAN or Tailscale. Use TLS 1.3, ALPN `rmuc-v2` and TCP **48723**. Bonjour service `_rmuc._tcp` advertises `v=2` and the first 12 hex characters of the tablet certificate fingerprint for discovery. Authenticate with the full SHA-256 of the DER certificate in both directions.
- Enrollment requires the tablet’s two-minute **PC sync → Pair PC** window and explicit confirmation of the same eight-digit TLS exporter code on both devices. Keep tablet approval on the local Qt bridge, preserve one desktop pin per tablet and reset sharing consent on unpair. Management SSH belongs to the installer. The tablet frame field `mac` means the connected desktop on either platform.
- Keep the Swift, C# and Qt clients compatible with `extensions/clipboard/tablet/daemon/store.go`. Store clipboard identities and tablet pins in the desktop app’s private `clipboard/pairing/` directory. Keep per-device sharing consent separate from library sign-in. The wire format is newline-delimited JSON. An item carries a lowercase UUID, kind, Base64 bytes, Unix expiry in seconds and SHA-256 of `kind + NUL + bytes`. Limits are 8 MiB and 8 million pixels. The default lifetime is 120 seconds.
- Acknowledge tablet items after the OS clipboard write succeeds. Keep replay IDs separate from the last content hash. Check the ownership marker and clipboard version before expiry or clearing. Keep automatic sharing opt-in, filter sensitive formats before reading payloads and keep clipboard contents out of logs.
- Qt text fields use `QClipboard`. Notebook text and Capture use xochitl’s separate `Clipboard` singleton. Place PNGs with `insertImageFileAsSceneItem(QUrl,QPointF)` in page coordinates and activate native Selection so the item can be moved. Let xochitl own document writes and synchronization.
- The Quick Settings screenshot waits for the panel to close and repaint, then sends a PNG without saving a copy on the tablet. Encode the framebuffer in memory. Keep any rm-shot fallback files in private tmpfs storage and remove them on success, failure or timeout.
- Share Menu uses the page bounds in scene coordinates and the native Capture renderer. Keep its results separate from a Marker capture and from the screenshot path. Verify the Line layout and Capture signatures before porting to other firmware.

## Building and activating

Build from `apps/rmcsv-native/` using `sh scripts/build-macos.sh` or `./scripts/build-windows.ps1`. Both platforms bundle the Go transport. Mac CI signs ad hoc. The Windows tray and Clipboard helper require the matching .NET 10 Desktop Runtime. Check clipboard ownership, sleep and both pairing confirmations on Windows when hardware is available. [Desktop build commands](apps/rmcsv-native/README.md)

From the relevant extension directory, `python3 scripts/build-tablet.py` builds locally. The Qt builder in `tools/qt-cross/` keeps experimental `--arch arm64` output under `build/arm64/`, separate from the ARMv7 install inputs. `tools/tablet_package.py` creates the SHA-256 manifest and file modes that the installers check. Preserve the manifest and active QMD ownership checks when changing install, update or rollback. For offline clipboard firmware checks, pass `--image` and `--hashtab` to `scripts/verify-firmware.py`. Its live mode, the device installers and the physical-screen utilities use SSH. Deploy only owned files under the home partition, preserve backups and let the user determine when xochitl reloads.

## Encrypted notebook backups

- My files lives under `/home/root/.local/share/remarkable/xochitl`. Capture only this tree for a notebook backup. Preserve notebooks, PDF and EPUB originals, nested page assets, folders, and Trash. Compare file membership and hashes before reporting completion. System settings, unrelated home files, and keys belong to a separate device backup only when requested.
- Use TSX for React components and TypeScript for other hosted reader source modules. Run `pnpm lint` and `pnpm fmt:check` for the hosted reader. Build it in `services/rmcsv/site/` with `pnpm install --frozen-lockfile` and `pnpm build`. The combined image serves Vite’s `dist/` on the API listener, with `{"relay":"."}` in runtime `config.json`. Preserve the IndexedDB schema and explicit relay URLs for existing readers.
- In `services/rmcsv`, keep relay imports limited to `internal/relay` and publicly verifiable records in `internal/wire`. The tablet and reader own content keys. Use `go build ./...` and `go vet ./...` from the module. Exercise changes with a disposable vault and compare restored bytes.
- Treat an absent, older, or divergent head as a hold. Review a verified native export before publication, retain the signed revision chain, and require exact paths for removals. For manual native enrollment, independently check the tablet identity and reader public key.
- The web reader draws original PDFs and native ink on the client. Keep PDF.js assets, the scene worker and their CSP in sync with the Go static-file handler and Docker input list. Signed-in web changes enter a bounded ciphertext queue with client-encrypted previews. The tablet-local HTTPS proxy turns accepted changes into a signed native sync root and notifies xochitl. xochitl owns all writes to My files. Preserve native generation preconditions, object hashes and verified chunk references. Screen frames are opt-in, authenticated and short-lived.
- Keep the website password on the endpoints. A normalized username locates the vault. Scrypt derives separate wrapping and retrieval keys. Only the wrapped reader identity, signed encrypted grant and retrieval credential hash belong in the relay’s sign-in record. The combined host delivers the browser code that processes the password. Treat control of that code as part of the trust boundary.
- Keep the legacy volume, account, routing and key recoverable during cutover. The stock native sync handlers and credentials belong on tablet loopback only. Keep their plaintext out of the hosted relay. Activation reuses the tablet’s TLS trust and existing paired identity. Keep the compatibility path reversible, seed from verified My files and hold empty or divergent roots.
