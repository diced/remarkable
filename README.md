# reMarkable projects

Tablet extensions for **reMarkable 2 · firmware 3.29.2.1 · XOVI + qt-resource-rebuilder**.

| Extension | In the stock interface |
| --- | --- |
| [Universal Clipboard](extensions/clipboard/README.md) | Share text, links, images and screenshots with macOS or Windows. |
| [Saved Tools](extensions/saved-tools/README.md) | Tap + beside the notebook pens for up to five extra presets. |
| [Tailscale](extensions/tailscale/README.md) | Check peers and toggle Vellum’s Tailscale connection in Quick Settings. |

## Self-hosted service

**rmcsv** serves encrypted backups and the reader website from a single container. Set a username and password on the tablet, then open the same URL on any computer to browse or export your latest backup, even while the tablet sleeps. [Setup and recovery](services/rmcsv/README.md)

## Tablet setup

Use Python 3 and Docker from the chosen extension’s directory.

1. **Build locally** with `python3 scripts/build-tablet.py`. Clipboard also requires Go 1.26+.
2. **Install** with `python3 scripts/device.py install`. The default SSH destination is `root@remarkable`. Override it with `--host root@HOST`.
3. **Activate** by saving your work and reloading xochitl through XOVI.

Use `inspect`, `update` or `uninstall` with the same device script. See [AGENTS.md](AGENTS.md) for development.

## Other tablets

The verified target is reMarkable 2 on **3.29.2.1**. From the repository root, run `python3 tools/tablet_compat.py --host root@HOST` for a read-only report of a tablet’s model, architecture, firmware and xochitl hash.

For porting, each extension accepts `python3 scripts/build-tablet.py --arch arm64` and writes to `build/arm64/`. The default ARMv7 build stays in `build/tablet/`. Installers use the verified target. Additional models need their own firmware resource checks and on-device validation.
