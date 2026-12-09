# Universal Clipboard

Share text, links and images between a reMarkable 2 and a Mac or Windows PC over a private LAN or Tailscale. Each tablet pairs with one desktop at a time. A desktop can remember multiple tablets.

## Set up the desktop

From `extensions/clipboard/`, build the tablet package with `python3 scripts/build-tablet.py`. Run `python3 scripts/device.py install` for a fresh install or `python3 scripts/device.py update` for an existing one. Save your notebook and reload xochitl using XOVI to activate the pairing panel. The installer uses management SSH. [Tablet prerequisites](../../README.md#tablet-setup)

| Desktop | Install or upgrade |
| --- | --- |
| **macOS 13+, Apple Silicon** | Unzip the app into `~/Applications/`. To upgrade, quit RMClipboard, replace the installed app with the signed app from the ZIP, and reopen it. For a source build, install Swift 5.9+ and Go 1.26+, then run `sh scripts/build-mac.sh`. The fresh-install script is `sh scripts/install-mac.sh`. |
| **Windows x64 or ARM64** | Install the matching **.NET 10 Desktop Runtime** and open `RMClipboard.exe`. To upgrade, quit from the tray and replace the executable. [Desktop Runtime](https://dotnet.microsoft.com/en-us/download/dotnet/10.0) |

For local macOS signing, save the Keychain identity name on one line in `~/.config/rmclipboard/signing-identity` (under `$XDG_CONFIG_HOME` if set). Without a config, the build uses ad-hoc signing. `RMUC_SIGN_IDENTITY` overrides the file for a single build.

Both apps bundle their connection helper. For a Windows source build, install the .NET 10 SDK and Go 1.26+, then run the command below. Use `win-arm64` in both places for ARM64.

```sh
dotnet publish windows/RMClipboard.csproj -c Release -r win-x64 -p:SelfContained=false -p:PublishSingleFile=true -p:DebugType=None -o build/win-x64
```

## GitHub builds

In GitHub Actions, open **Windows clipboard** or **macOS clipboard**, select a completed run, and download the app under **Artifacts**. Ubuntu runners cross-compile the Windows x64 and ARM64 executables. The macOS ZIP contains the Apple Silicon app. Choose **Run workflow** for a manual build.

GitHub Actions uses ad-hoc signing for every macOS build. No signing certificate is required.

## Pair and connect

**Upgrading from the SSH-based bridge?** Update the tablet and desktop together, then pair them again. Automatic sharing starts off.

1. On the tablet, open the **library sidebar → PC sync → Pair PC**. Keep the panel open.
2. On the desktop, choose **Pair reMarkable…** and enter the **tablet’s** Wi-Fi or Tailscale IP shown in its panel, or its reachable hostname.
3. Compare the eight digits on both screens. If they match, choose **Codes match** on each device within two minutes.

Pairing and clipboard traffic use TLS 1.3 over TCP **48723**. After pairing, Bonjour finds the tablet on your private LAN. To prefer Tailscale, set **Paired Devices → Connection Address…** to the tablet’s Tailscale address. This also works on Wi-Fi that isolates clients when both devices can reach each other through the tailnet and its access rules allow TCP 48723.

## Use the clipboard

| What you want to share | Action |
| --- | --- |
| Desktop text or link | Copy it, choose **Send to reMarkable**, then paste into a text field or notebook. |
| Desktop screenshot or image in a notebook or PDF | Copy the image and choose **Send to reMarkable**. On a notebook or PDF page, tap **Paste from PC** in the banner. You can also choose the Selection tool, hold the Marker on blank space, and tap **Paste from PC**. The image goes on the current visible layer. Drag it to move it or drag a corner to resize. |
| Selected handwriting or drawing | Tap the send icon next to Copy. The adjacent swatch switches the PNG background between **White** and **Clear**. |
| A region of a notebook or PDF | Choose **Selection → Capture**, draw around the region, then tap **Send to PC** in the banner. Paste normally on the desktop. |
| A full tablet screenshot | Tap **Send to PC** in Quick Settings. The tablet saves a PNG in `/home/root/screenshots/` and sends a copy to the desktop clipboard. On Windows, press **Ctrl+V** in the app where you want it. Shared images are excluded from **Win+V** history. |

**Automatic Sync** opts into sharing subsequent copies. **Pause Synchronization** suspends transfers. Shared items expire after two minutes by default. Change the lifetime or enable launch at login in the desktop menu. Both clients skip recognizable password-manager and sensitive formats. Unmarked text can still contain secrets.

To switch computers, choose **Unpair Selected Device…** on the connected desktop or **PC sync → Forget…** on the tablet. To remove the extension, run `python3 scripts/device.py uninstall` and reload xochitl. The installer archives the owned package and pairing state.
