# reMarkable projects

Tablet extensions for **reMarkable 2 · firmware 3.29.2.1 · XOVI + qt-resource-rebuilder**.

| Extension | In the stock interface |
| --- | --- |
| [Universal Clipboard](extensions/clipboard/README.md) | Share text, links, images and screenshots with [rmcsv for Mac or Windows](apps/rmcsv-native/README.md). Works while signed out. |
| [Saved Tools](extensions/saved-tools/README.md) | Choose up to five extra pens in the library sidebar and edit them in the notebook toolbar. |
| [Share Menu](extensions/share-menu/README.md) | Copy a page to your paired computer as a PNG or start Screen Share. |
| [Tailscale](extensions/tailscale/README.md) | Check peers and toggle Vellum’s Tailscale connection in Quick Settings. |

## Self-hosted service

**rmcsv** connects reMarkable’s built-in sync to a self-hosted, end-to-end encrypted library. Use the website, [Mac and Windows app](apps/rmcsv-native/README.md) or [iPhone app](apps/rmcsv-ios/README.md) to read, export, upload or edit. Changes sync automatically when your tablet is online. [Setup and recovery](services/rmcsv/README.md)

[Connect ChatGPT to rmcsv](services/rmcsv/CHATGPT.md) to send files and notes, organize a shared catalog, search handwriting and export matching pages as a PDF. Choose selected pages or have your tablet share all synced documents automatically. Your computer can be off once the handwriting index has synced.

See the [performance and validation report](PERFORMANCE.md) for measured changes, test coverage and upgrade instructions.

## Tablet setup

Use Python 3 and Docker from the chosen extension’s directory.

1. **Build locally** with `python3 scripts/build-tablet.py`. Clipboard also requires Go 1.26+.
2. **Install** with `python3 scripts/device.py install`. The default SSH destination is `root@remarkable`. Override it with `--host root@HOST`.
3. **Activate** by saving your work and reloading xochitl through XOVI.

Use `inspect`, `update` or `uninstall` with the same device script. See [AGENTS.md](AGENTS.md) for development.

## Other tablets

The verified target is reMarkable 2 on **3.29.2.1**. From the repository root, run `python3 tools/tablet_compat.py --host root@HOST` for a read-only report of a tablet’s model, architecture, firmware and xochitl hash.

For porting, each extension accepts `python3 scripts/build-tablet.py --arch arm64` and writes to `build/arm64/`. The default ARMv7 build stays in `build/tablet/`. Installers use the verified target. Additional models need their own firmware resource checks and on-device validation.
