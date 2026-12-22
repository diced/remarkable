#!/usr/bin/env python3
"""Manage the Share menu extension for the next xochitl launch."""
from pathlib import Path
import sys

root = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(root.parents[1] / "tools"))
from tablet_compat import manage_extension
from tablet_package import archive, staged_files


def package():
    ui = root / "tablet/ui"
    files = staged_files(root, ["share-menu.qmd", *(path.name for path in sorted(ui.glob("*.qml")))])
    files[".share-menu-owner"] = b"share-menu-1\n"
    return archive(files)


CLIPBOARD_CHECK = r"""
[ -d "$share/rmuc" ] || fail "Install Universal Clipboard before installing Share menu"
owned rmuc
# Both phases of page capture require a Qt invokable in the bridge.
for page_method in requestPage sendPage; do
    LC_ALL=C tr '\000' '\n' <"$share/rmuc/native/librmucnative.so" |
        LC_ALL=C grep -qx "$page_method" || fail "Update Universal Clipboard before installing Share menu"
done
"""


if __name__ == "__main__":
    raise SystemExit(manage_extension(
        __doc__, "share-menu", "Share menu", package, requires=CLIPBOARD_CHECK,
    ))
