#!/usr/bin/env python3
"""Manage the Share menu extension for the next xochitl launch."""
import argparse
import os
from pathlib import Path
import sys

root = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(root.parents[1] / "tools"))
from tablet_compat import TARGET_CHECK, run_on_tablet
from tablet_package import archive


def package():
    source = root / "tablet/ui"
    files = {".share-menu-owner": b"share-menu-1\n"}
    for path in [source / "share-menu.qmd", *sorted(source.glob("*.qml"))]:
        staged = root / "build/tablet" / path.name
        data = path.read_bytes()
        if not staged.is_file() or staged.read_bytes() != data:
            raise SystemExit(f"Missing or stale {path.name}. Run scripts/build-tablet.py.")
        files[path.name] = data
    return archive(files)


base = TARGET_CHECK + r'''
set -eu
umask 077
share=/home/root/.local/share
app=$share/share-menu
qrr=/home/root/xovi/exthome/qt-resource-rebuilder
patch=$qrr/share-menu.qmd
fail() { echo "$*" >&2; exit 1; }
absent() { [ ! -e "$1" ] && [ ! -L "$1" ]; }
home_dir() {
    [ -d "$1" ] && [ "$(readlink -f "$1")" = "$1" ] && [ "$(stat -c %d "$1")" = "$(stat -c %d /home)" ] || fail "Unexpected directory: $1"
}
verify() {
    home_dir "$1"
    [ -f "$1/.$2-owner" ] && [ ! -L "$1/.$2-owner" ] && [ "$(cat "$1/.$2-owner")" = "$2-1" ] || fail "Unrecognized package: $1"
    [ -f "$1/$2.qmd" ] && [ ! -L "$1/$2.qmd" ] || fail "Missing or unexpected QMD: $1"
    [ -f "$1/MANIFEST" ] && [ ! -L "$1/MANIFEST" ] || fail "Missing manifest: $1"
    (cd "$1" && sha256sum -c MANIFEST >/dev/null) || fail "Package has local edits: $1"
}
owned() {
    verify "$share/$1" "$1"
    [ -f "$qrr/$1.qmd" ] && [ ! -L "$qrr/$1.qmd" ] && [ "$qrr/$1.qmd" -ef "$share/$1/$1.qmd" ] || fail "QMD ownership mismatch: $1"
}
supported() {
    require_verified_tablet || return 1
    [ -f "$qrr/hashtab" ] && [ -f /home/root/xovi/extensions.d/qt-resource-rebuilder.so ] || fail "Missing qt-resource-rebuilder"
    [ -d "$share/rmuc" ] || fail "Install Universal Clipboard before installing Share menu"
    owned rmuc
    # Qt embeds each invokable name as a NUL-terminated string in the bridge.
    LC_ALL=C tr '\000' '\n' <"$share/rmuc/native/librmucnative.so" | LC_ALL=C grep -qx sendPage || fail "Update Universal Clipboard before installing Share menu"
}
stage_package() {
    stage=$(mktemp -d "$share/.share-menu-stage.XXXXXX")
    trap 'if [ -d "$stage" ]; then rm -rf "$stage"; fi' EXIT
    (cd "$stage" && tar -xzf -)
    verify "$stage" share-menu
}
replace() {
    backup=$(mktemp -d "$share/.share-menu-previous.XXXXXX")
    ln "$1/share-menu.qmd" "$backup/next"
    mv "$app" "$backup/package"
    if ! mv "$1" "$app"; then mv "$backup/package" "$app"; exit 1; fi
    if ! mv -f "$backup/next" "$patch"; then mv "$app" "$1"; mv "$backup/package" "$app"; exit 1; fi
    echo "Staged Share menu. Previous package: $backup/package"
}
[ "$(stat -c %d /home)" != "$(stat -c %d /)" ] || fail "Home partition is not mounted"
home_dir "$share"; home_dir "$qrr"
exec 9<"$share"; flock -x 9
'''

actions = {
    "inspect": r'''require_verified_tablet
if absent "$app" && absent "$patch"; then echo "Share menu is not installed"; else owned share-menu; echo "Share menu installed"; fi''',
    "install": r'''supported
absent "$app" && absent "$patch" || fail "A package already occupies a Share menu path"
stage_package
mv "$stage" "$app"
if ! ln "$app/share-menu.qmd" "$patch"; then mv "$app" "$stage"; fail "QMD name collision"; fi
echo "Installed Share menu for the next xochitl launch."''',
    "update": r'''supported; owned share-menu
stage_package
if cmp -s "$stage/MANIFEST" "$app/MANIFEST"; then echo "Share menu is up to date"; exit 0; fi
# Link to the exact predecessor so rollback never guesses from timestamps.
ln "$patch" "$stage/.previous"
replace "$stage"''',
    "rollback": r'''supported; owned share-menu
[ -f "$app/.previous" ] && [ ! -L "$app/.previous" ] || fail "No previous Share menu release"
for old in "$share"/.share-menu-previous.*/package; do
    if [ "$app/.previous" -ef "$old/share-menu.qmd" ]; then
        verify "$old" share-menu
        replace "$old"
        exit 0
    fi
done
fail "Previous Share menu release missing"''',
    "uninstall": r'''owned share-menu
backup=$(mktemp -d "$share/.share-menu-disabled.XXXXXX")
mv "$patch" "$backup/disabled.qmd"
if ! mv "$app" "$backup/package"; then mv "$backup/disabled.qmd" "$patch"; exit 1; fi
echo "Disabled Share menu. Backup: $backup"''',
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
