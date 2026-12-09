# Saved Tools

Keep up to **five extra pens** beside the two stock pens in a notebook. Each slot remembers the pen type, color, width and highlighter snap setting.

| Action | Gesture |
| --- | --- |
| Add a pen | Tap **+** after the pens. The new slot starts with the current writing pen’s settings. |
| Write with a saved pen | Tap its slot. |
| Edit or remove a pen | Tap the selected slot again. Change its settings in place or choose **Remove tool**. |

## Install and manage

Build and install from `extensions/saved-tools/` using the [tablet setup](../../README.md#tablet-setup). The extension uses the stock writing toolbar and runs inside xochitl.

`python3 scripts/device.py rollback` stages the previous release. Before returning to a three-slot release, remove any fourth and fifth slots if you want the older release to display your presets. Uninstalling disables the toolbar change and retains your presets in `~/.local/state/saved-tools/`.
