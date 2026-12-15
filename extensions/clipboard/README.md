# Universal Clipboard

Share text, links and images between a reMarkable 2 and a Mac or Windows PC over a private LAN or Tailscale. Each tablet pairs with one desktop at a time. A desktop can remember multiple tablets.

## Set up

1. Install [rmcsv for Mac or Windows](../../apps/rmcsv-native/README.md). Open **Clipboard** in the sidebar or use the clipboard icon on the sign-in screen. Choose **Enable Clipboard**. You can use it without an account or server.
2. Follow the [tablet setup](../../README.md#tablet-setup) from `extensions/clipboard/`. If PC sync is already installed, skip this step.

## Pair and connect

1. On the tablet, open the **library sidebar → PC sync → Pair PC**. Keep the panel open.
2. On the desktop, choose **Pair reMarkable…** and enter the **tablet’s** Wi-Fi or Tailscale IP shown in its panel, or its reachable hostname.
3. Compare the eight digits on both screens. If they match, choose **Codes match** on each device within two minutes.

Pairing and clipboard traffic use TLS 1.3 over TCP **48723**. After pairing, Bonjour finds the tablet on your private LAN. To prefer Tailscale, set **Clipboard → Address…** to the tablet’s Tailscale address. This also works on Wi-Fi that isolates clients when both devices can reach each other through the tailnet and its access rules allow TCP 48723.

## Use the clipboard

| What you want to share | Action |
| --- | --- |
| Desktop text or link | Copy it, choose **Send to reMarkable**, then paste into a text field or notebook. |
| Desktop screenshot or image in a notebook or PDF | Copy the image and choose **Send to reMarkable**. On a notebook or PDF page, tap **Paste from PC** in the banner. You can also choose the Selection tool, hold the Marker on blank space, and tap **Paste from PC**. The image goes on the current visible layer. Drag it to move it or drag a corner to resize. |
| Selected handwriting or drawing | Tap the send icon next to Copy. The adjacent swatch switches the PNG background between **White** and **Clear**. |
| A full notebook or PDF page | With [Share Menu](../share-menu/README.md) installed, choose **… → Share → Copy page to PC**. Paste the PNG on your computer. |
| A region of a notebook or PDF | Choose **Selection → Capture**, draw around the region, then tap **Send to PC** in the banner. Paste normally on the desktop. |
| A full tablet screenshot | Tap **Send to PC** in Quick Settings. The panel closes and the tablet sends a PNG to the desktop clipboard without keeping a copy on the tablet. On Windows, press **Ctrl+V** in the app where you want it. Shared images are excluded from **Win+V** history. |

**Automatic sync** opts into sharing subsequent copies. **Pause sync** suspends transfers. Shared items expire after two minutes by default. Use **Expire after** to change the lifetime. The app skips recognizable password-manager and sensitive formats. Unmarked text can still contain secrets.

To switch computers, choose **Clipboard → Unpair…** on the connected desktop or **PC sync → Forget PC…** on the tablet. To remove the extension, run `python3 scripts/device.py uninstall` and reload xochitl. The installer archives the owned package and pairing state.
