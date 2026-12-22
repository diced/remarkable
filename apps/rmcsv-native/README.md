# rmcsv for Mac and Windows

Read, edit and export notebooks from an [rmcsv server](../../services/rmcsv/README.md). Universal Clipboard works without signing in.

## Get started

Update the rmcsv server first. This desktop release uses the new library state endpoint.

1. Download the **rmcsv for macOS** or **rmcsv for Windows** artifact from GitHub Actions.
2. Open the app and enter your server address, username and password. HTTPS is the default.
3. Choose **Keep me signed in** to keep bookmarks, reading positions, sorting and offline files between launches.

| Platform | Requirements |
| --- | --- |
| Mac | Apple Silicon, macOS 14 or later |
| Windows | Extract the x64 or ARM64 archive and open `rmcsv.exe`. Clipboard and the system tray are built in. |

## Library and reader

The active window follows signed revisions and pending changes. Switching back to the app picks up missed changes. If a book is already open, use **Reload** to switch to the new version when you’re ready.

On Windows use **Ctrl** for **⌘**, Alt+Left/Right for history, Alt+Up for the parent folder and F11 for full screen.

| Task | How |
| --- | --- |
| Quick Open | **⌘K** or **⌘⇧F** searches file names, folders and handwritten pages together. Exact titles come first. Return opens a file or jumps to a matched page. Shift+Return reveals the file in its folder. ⌘Return opens the file or matching page in a new window. |
| Browse | **⌘1–5** open My files, Recents, Favorites, Trash or Available Offline. ⌘↑ goes up a folder. ⌘N opens a window. |
| Select | Space previews a file. Return opens it. Right-click or Shift+F10 opens actions. |
| Find | **⌘F** searches names in the library. In a document it finds typed notes, PDF text and handwritten annotations. Return and Shift+Return step through matching pages. |
| Sort | Click **Name** or **Modified** again to reverse direction. The clock restores opening order in Recents. |
| Import | Drop PDFs, EPUBs or .rmdoc files onto the library or press **⌘O**. The limit is 64 MiB per file. Pending changes wait for tablet sync. |
| Read | Pinch to zoom. Click the zoom label for Fit or Width. Arrow keys turn pages and Page Up or Page Down scrolls long sheets. Reopening a notebook resumes your place on the sheet. **⌘G** jumps to a page. **⌘[** and **⌘]** retrace jumps. |
| Bookmark | **⌘D** marks or unmarks a page on this computer. Use the thumbnail rail to show bookmarks or annotations. |
| Read offline | With **Keep me signed in**, right-click a synced file and choose **Download for Offline Use**. **⌘5** lists cached files. Older files may be evicted at 512 MiB. |

Documents can be up to 256 MiB. EPUB previews need a tablet-generated PDF. Custom templates and text layout may differ.

### Handwriting search

Use **⌘⇧F** across the library or **⌘F** in one document. Select a result to jump to its page. Temporary boxes mark the matching words or line. **Possible match** means an alternate reading or close spelling. Press **Esc** to dismiss the highlights.

**After upgrading**, keep your existing index and run **Index now** once while online. The reader checks earlier results against the current page order and reuses matching pages. If a document isn't cached, its handwriting results may be incomplete offline until that check finishes. If you sync handwriting, update every participating desktop. For ChatGPT, follow the [connection upgrade steps](../../services/rmcsv/CHATGPT.md#upgrading-an-existing-connection).

- **Settings → General → Handwriting search** offers Manual (default), Hourly, Every 6 hours and Daily. **Index now** starts a pass. **Stop** interrupts it.
- **Only run scheduled indexing when plugged in** starts checked. Unplugging pauses scheduled work. You can still search or use **Index now**. Power saving also pauses automatic updates.
- The first pass downloads missing notebooks and annotated PDFs as needed. Later passes reuse unchanged pages. Indexing slows when all library windows are hidden or minimized and stops when the last one closes.
- **Keep me signed in** saves the encrypted index locally until sign-out. Otherwise it stays in memory for this session. Searches always run locally.
- **Sync handwriting between computers** is off by default. Enable it on each computer to exchange existing results. **Index now** and scheduled passes sync completed results. Search checks for a matching copy before recognizing missing pages. Changed documents need fresh results.
- Photos and scans are excluded. Some PDF fonts provide text without positions. On Windows, install handwriting support for your language. Pages with corrections or pasted images may be skipped to avoid reading covered writing.

### Storage

**Settings → Storage** shows the server’s retained data, the latest snapshot including Trash, and local storage. Use the refresh icon to update the figures.

- **Synced handwriting → Remove…** disables sync here and clears the server copy. Other computers can upload their results again. Local results and notebooks are preserved.
- **File cache → Remove…** removes offline copies. The file list stays available. Reopening a file may require a connection.
- **Clear…** stops indexing and clears handwriting results. Search or a scheduled run can rebuild them. The local database reuses freed space.

## Export and PDF tools

- **⌘E** opens the grid. Click pages, Shift-click a range, or type `1, 3–7, 9`. **Annotated** and **Bookmarks** can include adjacent sheets. In Find, the export icon selects matching pages.
- Review **Selected only**. Undo with **⌘Z** or redo with **⌘⇧Z**. **⌘⇧C** copies one page as PNG from the grid or reader.
- Choose a combined PDF, separate PDFs, PNG or SVG. Originals and .rmdoc archives always include the whole document.
- Previews, PNG and SVG use the PDF’s default layer visibility for annotations. If a rule makes visibility uncertain, the reader skips that annotation and shows a warning. Choose **Original PDF** to preserve layered annotations and their rules.
- **Edit selected** opens PDF tools. Arrange, duplicate (**⌘D**), reverse, split, interleave, crop or add note pages. **⌘F** finds a file to append. Cropping leaves the hidden content in the file.
- Save or send a copy before closing. You can cancel during preparation. Confirmed saves finish before the window closes.

## Clipboard and Screen Share

**Clipboard** uses the [tablet extension](../../extensions/clipboard/README.md) over Wi-Fi or Tailscale. Enable Clipboard, open **PC sync → Pair PC** on the tablet and confirm the matching codes. Send manually or opt into automatic sharing. On Mac, use **Allow…** and **Test** to check notifications.

**Screen Share** opens from the sidebar. Tap Screen Share in the tablet’s Quick Settings. Click the picture or press **F** for full screen. Press **R** to rotate or **⌘⇧C** to copy a snapshot without controls.

The app quits with the last window unless you enable the menu bar or tray in Settings. In tray mode library polling stops, active downloads finish and Clipboard stays available if enabled. **Quit rmcsv** stops the app.

## Local storage

The app never saves your password. The Mac Secure Enclave or Windows DPAPI protects saved credentials and private pairing keys. Preferences contain document and page IDs, tablet addresses and public certificate fingerprints.

- Mac stores data in `~/Library/Application Support/rmcsv/`. Windows uses `%LOCALAPPDATA%\rmcsv`.
- Sign out to remove local reader credentials, preferences and offline files. **Clipboard → Unpair** removes the tablet pairing separately.

## Build locally

Install Rust via rustup. Run the command from this directory.

| Platform | Toolchain | Command | Output |
| --- | --- | --- | --- |
| Mac | Xcode Command Line Tools and Go 1.26+ | `sh scripts/build-macos.sh` | `build/rmcsv.app` |
| Windows | Visual Studio C++ Build Tools and Windows SDK | `./scripts/build-windows.ps1` | `build/win-x64` or `build/win-arm64` |

Xcode 26 or newer builds the adaptive Mac icon when `../rmcsv-ios/AppIcon.icon` is available. Other builds use the static `assets/Icon.svg`. For local signing, set `~/.config/rmcsv/signing-identity` or `RMCSV_SIGN_IDENTITY`. CI and unconfigured builds use ad-hoc signing.
