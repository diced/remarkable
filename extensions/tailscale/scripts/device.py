#!/usr/bin/env python3
"""Install, update, inspect or remove the Tailscale Quick Settings extension."""
import argparse
import os
from pathlib import Path
import sys

root = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(root.parents[1] / "tools"))
from tablet_compat import TARGET_CHECK, run_on_tablet
from tablet_package import archive

ui_files = ["tailscale-quick.qmd", "Tile.qml", "Details.qml", "States.js"]


def package():
    build = root / "build/tablet"
    files = {name: (build / name).read_bytes()
             for name in [*ui_files, "native/qmldir", "native/libtailscalequick.so"]}
    for name in [*ui_files, "native/qmldir"]:
        source = root / "ui" / name if name in ui_files else root / name
        if files[name] != source.read_bytes():
            raise SystemExit(f"Stale {name}. Run scripts/build-tablet.py.")
    files[".tailscale-quick-owner"] = b"tailscale-quick-1\n"
    return archive(files)


base = TARGET_CHECK + r'''
set -eu
umask 077
share=/home/root/.local/share
app=$share/tailscale-quick
qrr=/home/root/xovi/exthome/qt-resource-rebuilder
patch=$qrr/tailscale-quick.qmd
fail() { echo "$*" >&2; exit 1; }
absent() { [ ! -e "$1" ] && [ ! -L "$1" ]; }
home_dir() {
    [ -d "$1" ] && [ "$(readlink -f "$1")" = "$1" ] && [ "$(stat -c %d "$1")" = "$(stat -c %d /home)" ] || fail "Unexpected directory: $1"
}
owned() {
    home_dir "$app"
    [ -f "$app/.tailscale-quick-owner" ] && [ ! -L "$app/.tailscale-quick-owner" ] && [ "$(cat "$app/.tailscale-quick-owner")" = tailscale-quick-1 ] || fail "Unrecognized extension"
    [ -f "$patch" ] && [ ! -L "$patch" ] && [ "$(stat -c %d:%i "$patch")" = "$(stat -c %d:%i "$app/tailscale-quick.qmd")" ] || fail "QMD ownership mismatch"
    (cd "$app" && sha256sum -c MANIFEST >/dev/null) || fail "Installed package has local edits"
}
supported() {
    require_verified_tablet || return 1
    [ -f "$qrr/hashtab" ] && [ -f /home/root/xovi/extensions.d/qt-resource-rebuilder.so ] || fail "Missing qt-resource-rebuilder"
}
[ "$(stat -c %d /home)" != "$(stat -c %d /)" ] || fail "Home partition is not mounted"
home_dir "$share"; home_dir "$qrr"
exec 9<"$share"; flock -x 9
'''
stage = r'''
stage=$(mktemp -d "$share/.tailscale-quick-stage.XXXXXX")
trap 'if [ -d "$stage" ]; then rm -rf "$stage"; fi' EXIT
(cd "$stage" && tar -xzf - && sha256sum -c MANIFEST >/dev/null)
'''
actions = {
    "inspect": r'''supported
if absent "$app" && absent "$patch"; then echo "Extension not installed"; else owned; echo "Extension installed"; fi
if [ -S /run/tailscale/tailscaled.sock ]; then echo "Tailscale socket present"; else echo "Tailscale socket unavailable"; fi''',
    "install": r'''supported
absent "$app" && absent "$patch" || fail "A package already occupies this path"
''' + stage + r'''
mv "$stage" "$app"
if ! ln "$app/tailscale-quick.qmd" "$patch"; then mv "$app" "$stage"; fail "QMD name collision"; fi
echo "Installed Tailscale Quick Settings. Load it at the next xochitl reload."''',
    "update": "supported; owned\n" + stage + r'''
backup=$(mktemp -d "$share/.tailscale-quick-previous.XXXXXX")
ln "$stage/tailscale-quick.qmd" "$stage/.next-qmd"
mv "$app" "$backup/package"
if ! mv "$stage" "$app"; then mv "$backup/package" "$app"; exit 1; fi
if ! mv -f "$app/.next-qmd" "$patch"; then mv "$app" "$stage"; mv "$backup/package" "$app"; exit 1; fi
echo "Updated. Previous package: $backup/package"''',
    "uninstall": r'''owned
backup=$(mktemp -d "$share/.tailscale-quick-disabled.XXXXXX")
mv "$patch" "$backup/disabled.qmd"
if ! mv "$app" "$backup/package"; then mv "$backup/disabled.qmd" "$patch"; exit 1; fi
echo "Disabled Tailscale Quick Settings. Backup: $backup"'''
}

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=actions)
    parser.add_argument("--host", default=os.getenv("RM_HOST", "root@remarkable"))
    args = parser.parse_args()
    data = package() if args.action in ("install", "update") else None
    return run_on_tablet(args.host, base + actions[args.action], data)


if __name__ == "__main__":
    raise SystemExit(main())
