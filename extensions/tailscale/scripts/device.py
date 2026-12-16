#!/usr/bin/env python3
"""Install, update, inspect or remove the Tailscale Quick Settings extension."""
from pathlib import Path
import sys

root = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(root.parents[1] / "tools"))
from tablet_compat import manage_extension
from tablet_package import archive, staged_files


def package():
    files = staged_files(
        root, ["tailscale-quick.qmd", "Tile.qml", "Details.qml", "States.js"],
        binaries=["native/libtailscalequick.so"], source=".",
    )
    files[".tailscale-quick-owner"] = b"tailscale-quick-1\n"
    return archive(files)


SOCKET_STATUS = """
if [ -S /run/tailscale/tailscaled.sock ]; then
    echo "Tailscale socket present"
else
    echo "Tailscale socket unavailable"
fi
"""


if __name__ == "__main__":
    raise SystemExit(manage_extension(
        __doc__, "tailscale-quick", "Tailscale Quick Settings", package, inspect=SOCKET_STATUS,
    ))
