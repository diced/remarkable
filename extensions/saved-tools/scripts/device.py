#!/usr/bin/env python3
"""Stage the Saved Tools notebook extension for the next xochitl launch."""
import argparse
import hashlib
import os
from pathlib import Path
import re
import shlex
import sys

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT.parents[1] / "tools"))
from tablet_compat import TARGET_CHECK, run_on_tablet
from tablet_package import archive, manifest

PATCH = "saved-tools.qmd"
INSTALL_ROOT = "/home/root/.local/share/saved-tools"


def package(root=ROOT):
    ui = root / "tablet/ui"
    build = root / "build/tablet"
    source = {name: ui / name for name in (PATCH, "Store.qml", "SavedPen.qml")}
    source["native/qmldir"] = root / "tablet/native/qmldir"
    pieces = {}
    for name, path in source.items():
        data = (build / name).read_bytes()
        if path.read_bytes() != data:
            raise SystemExit(f"Stale {name}. Run scripts/build-tablet.py.")
        pieces[name] = data
    library = "native/libsavedtools.so"
    pieces[library] = (build / library).read_bytes()

    # Each patched scene keeps absolute URLs for the release it loaded. Updating
    # the published QMD does not move the assets used by an existing scene.
    key = hashlib.sha256(b"saved-tools-release-v1\n" + manifest(pieces)).hexdigest()
    prefix = INSTALL_ROOT.encode()
    local_url = re.compile(re.escape(prefix) + rb"""(?=/|["'])""")
    versioned = prefix + b"/releases/" + key.encode()
    for name in source:
        pieces[name] = local_url.sub(versioned, pieces[name])
    return key, archive(pieces)


BASE = TARGET_CHECK + r'''
set -eu
umask 077
share=/home/root/.local/share
app=$share/saved-tools
releases=$app/releases
qrr=/home/root/xovi/exthome/qt-resource-rebuilder
patch=$qrr/saved-tools.qmd
fail() { echo "$*" >&2; exit 1; }
absent() { [ ! -e "$1" ] && [ ! -L "$1" ]; }
home_dir() {
    [ -d "$1" ] && [ "$(readlink -f "$1")" = "$1" ] && [ "$(stat -c %d "$1")" = "$(stat -c %d /home)" ] || fail "Unexpected directory: $1"
}
supported() {
    require_verified_tablet || return 1
    [ -f "$qrr/hashtab" ] && [ -f /home/root/xovi/extensions.d/qt-resource-rebuilder.so ] || fail "Missing qt-resource-rebuilder"
}
owned() {
    home_dir "$app"; home_dir "$releases"
    [ -f "$app/.saved-tools-owner" ] && [ ! -L "$app/.saved-tools-owner" ] && [ "$(cat "$app/.saved-tools-owner")" = saved-tools-1 ] || fail "Unrecognized package"
}
verify() {
    home_dir "$1"
    [ -f "$1/MANIFEST" ] && [ ! -L "$1/MANIFEST" ] || fail "Missing release manifest"
    (cd "$1" && sha256sum -c MANIFEST >/dev/null) || fail "Release has local edits: $1"
}
release_for() {
    [ -f "$1" ] && [ ! -L "$1" ] || fail "Expected an owned QMD: $1"
    for candidate in "$releases"/*; do
        if [ -f "$candidate/saved-tools.qmd" ] && [ ! -L "$candidate/saved-tools.qmd" ] && [ "$candidate/saved-tools.qmd" -ef "$1" ]; then
            verify "$candidate"
            echo "$candidate"
            return
        fi
    done
    fail "QMD ownership mismatch: $1"
}
scratch() {
    stage=$(mktemp -d "$share/.saved-tools-stage.XXXXXX")
    trap 'rm -rf "$stage"' EXIT
}
publish() {
    target=$1
    if absent "$patch"; then
        ln "$target/saved-tools.qmd" "$patch" || fail "QMD name collision"
    elif [ "$active" != "$target" ]; then
        # Record the return path for this exact target before the atomic switch.
        # A retry after an interrupted publish still finds the old release intact.
        back=$app/rollback-${target##*/}.qmd
        if ! absent "$back"; then release_for "$back" >/dev/null; fi
        if absent "$back" || [ ! "$back" -ef "$active/saved-tools.qmd" ]; then
            ln "$active/saved-tools.qmd" "$stage/return"
            mv -f "$stage/return" "$back"
        fi
        ln "$target/saved-tools.qmd" "$stage/next"
        mv -f "$stage/next" "$patch"
    fi
}
[ "$(stat -c %d /home)" != "$(stat -c %d /)" ] || fail "Home partition is not mounted"
home_dir "$share"; home_dir "$qrr"
exec 9<"$share"; flock -x 9
'''

STAGE = r'''
scratch
mkdir "$stage/package"
(cd "$stage/package" && tar -xzf - && sha256sum -c MANIFEST >/dev/null)
if absent "$app"; then
    mkdir -p "$stage/owner/releases"
    echo saved-tools-1 >"$stage/owner/.saved-tools-owner"
    mv "$stage/owner" "$app"
fi
owned
target="$releases/$key"
if absent "$target"; then
    mv "$stage/package" "$target"
else
    verify "$target"
    cmp -s "$stage/package/MANIFEST" "$target/MANIFEST" || fail "Release manifest mismatch"
fi
publish "$target"
echo "Staged Saved Tools for the next xochitl launch."
'''

ACTIONS = {
    "inspect": r'''supported
if absent "$app" && absent "$patch"; then echo "Saved Tools is not installed"; exit 0; fi
owned
if absent "$patch"; then echo "Saved Tools is disabled"; else release_for "$patch"; fi''',
    "install": r'''supported
active=
if ! absent "$app"; then owned; fi
if ! absent "$patch"; then
    active=$(release_for "$patch")
    [ "$active" = "$releases/$key" ] || fail "Saved Tools is already installed; use update"
fi
''' + STAGE,
    "update": 'supported; owned; active=$(release_for "$patch")\n' + STAGE,
    "rollback": r'''supported; owned
active=$(release_for "$patch")
previous=$app/rollback-${active##*/}.qmd
absent "$previous" && fail "No previous active release"
target=$(release_for "$previous")
scratch
publish "$target"
echo "Previous Saved Tools release staged for the next xochitl launch."''',
    "uninstall": r'''owned
if absent "$patch"; then echo "Saved Tools is already disabled"; exit 0; fi
active=$(release_for "$patch")
rm "$patch"
echo "Saved Tools removed from the active QMDs. Presets and release files are retained."''',
}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=ACTIONS)
    parser.add_argument("--host", default=os.getenv("RM_HOST", "root@remarkable"))
    args = parser.parse_args()
    key, archive = package() if args.action in ("install", "update") else ("", None)
    script = BASE + f"key={shlex.quote(key)}\n" + ACTIONS[args.action]
    return run_on_tablet(args.host, script, archive)


if __name__ == "__main__":
    raise SystemExit(main())
