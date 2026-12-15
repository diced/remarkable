# Saved Tools

Open the **library sidebar → Saved pens** and choose **None** or **1–5 extra pens**. The two standard pens stay available. Reducing the count hides pens and preserves each pen’s type, color, width and highlighter snap setting.

| Action | Gesture |
| --- | --- |
| Add a pen | Choose a higher count in **Saved pens**. Hidden pens return first. New slots start with the current writing pen’s settings. |
| Write with a saved pen | Tap its slot. |
| Edit or remove a pen | Tap the selected slot again. Change its settings in place or choose **Remove tool**. |

In landscape, the saved pen picker spreads its controls across the page. The toolbar adjusts the button spacing to fit the dock.

## Install and manage

Build and install from `extensions/saved-tools/` using the [tablet setup](../../README.md#tablet-setup). The extension uses the stock writing toolbar and runs inside xochitl.

`python3 scripts/device.py rollback` stages the previous release. Before returning to a three-slot release, remove any fourth and fifth slots if you want the older release to display your presets. Uninstalling disables the toolbar change and retains your presets in `~/.local/state/saved-tools/`.
