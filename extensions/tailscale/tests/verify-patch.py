#!/usr/bin/env python3
"""Check both native toggle layouts and the firmware guard against a reMarkable 2 image."""
import argparse
from compression import zstd
import hashlib
from pathlib import Path
import re
import struct
import subprocess
import tempfile

root = Path(__file__).resolve().parents[1]
parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("--image", type=Path, required=True)
parser.add_argument("--hashtab", type=Path, required=True)
parser.add_argument("--qmldiff", default="qmldiff")
args = parser.parse_args()
image = args.image.read_bytes()
if hashlib.sha256(image).hexdigest() != "dec257e07b443685a612a058119a88ede6dcba5365b81e265180785851ada6cc":
    raise SystemExit("Unsupported xochitl executable")

# Offsets of the length-prefixed RCC entries in this exact executable.
def resource(start):
    size, = struct.unpack_from(">I", image, start - 4)
    return zstd.decompress(image[start:start + size])

assert b"ArkControls.StateSwitch {" in resource(20137376 + 1621 + 4)
folder = Path("qt/qml/xofm/modules/settings/qml/quicksettings")
layouts = {folder / "ToggleColumn.qml": 17120653, folder / "ToggleGrid.qml": 17120873}
with tempfile.TemporaryDirectory() as temp:
    workspace = Path(temp)
    (workspace / "src" / folder).mkdir(parents=True)
    for path, offset in layouts.items():
        (workspace / "src" / path).write_bytes(resource(offset))
    for version in ("3.29.2.1", "3.29.2.2"):
        output = workspace / version
        result = subprocess.run([args.qmldiff, "apply-diffs", "--version", version, "--hashtab", args.hashtab,
                                 workspace / "src", output, root / "ui/tailscale-quick.qmd"],
                                capture_output=True, text=True)
        if result.returncode or re.search(r"could not locate|traverse failed|panic", result.stderr, re.I):
            raise SystemExit(result.stderr or "QMD application failed")
        for path in layouts:
            patched = output / path
            if version == "3.29.2.1":
                qml = patched.read_text()
                assert qml.count('objectName: "tailscaleQuickTile"') == 1
                assert qml.index("WidgetLoader") < qml.index("id: tailscaleTileLoader")
                assert "file:///home/root/.local/share/tailscale-quick/Tile.qml" in qml
                assert "model: root.toggles" in qml
            else:
                assert not patched.exists() or patched.read_bytes() == resource(layouts[path])
print("Verified the stock StateSwitch, both native toggle layouts and the firmware guard.")
