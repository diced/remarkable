#!/usr/bin/env python3
"""Install, inspect, start, or remove Universal Clipboard on the supported reMarkable 2."""
import argparse
import os
from pathlib import Path
import sys

root = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(root.parents[1] / "tools"))
from tablet_compat import TARGET_CHECK, run_on_tablet
from tablet_package import archive

ui_files = [
    "rmuc.qmd", "Access.qml", "Host.qml", "Settings.qml", "NotebookEdge.qml",
    "ScreenCapture.qml", "ScreenRequest.qml",
]

prefix = TARGET_CHECK + r'''
set -eu
umask 077
share=/home/root/.local/share
app=$share/rmuc
state=/home/root/.local/state/rmuc
qrr=/home/root/xovi/exthome/qt-resource-rebuilder
patch=$qrr/rmuc.qmd
fail() { echo "$*" >&2; exit 1; }
absent() { [ ! -e "$1" ] && [ ! -L "$1" ]; }
dir() { [ -d "$1" ] && [ "$(readlink -f "$1")" = "$1" ] || fail "Unexpected directory: $1"; }
homefs() { dir "$1"; [ "$(stat -c %d "$1")" = "$(stat -c %d /home)" ] && [ "$(stat -c %d /home)" != "$(stat -c %d /)" ] || fail "Expected home partition"; }
owned() { dir "$app"; [ -f "$app/.rmuc-owner" ] && [ ! -L "$app/.rmuc-owner" ] && [ "$(cat "$app/.rmuc-owner")" = rmuc-1 ] || fail "Unrecognized package"; }
owned_patch() {
    [ -f "$patch" ] && [ ! -L "$patch" ] && [ "$patch" -ef "$app/rmuc.qmd" ] || fail "Active QMD ownership mismatch"
}
device() {
    require_verified_tablet || return 1
    homefs "$share"; homefs "$qrr"
    [ -f "$qrr/hashtab" ] && [ -f /home/root/xovi/extensions.d/qt-resource-rebuilder.so ] || fail "Missing qt-resource-rebuilder"
}
lock() { homefs "$share"; exec 9<"$share"; flock -x 9; }
running() {
    for p in /proc/[0-9]*/exe; do
        if [ "$(readlink "$p" || true)" = "$app/rmucd" ] &&
           [ "$(tr '\000' '\n' <"${p%/exe}/cmdline" 2>/dev/null | tail -n +2)" = serve ]; then
            n=${p#/proc/}; echo "${n%/exe}"; return 0
        fi
    done
    return 1
}
stop_service() {
    [ -n "$1" ] && [ "$(readlink "/proc/$1/exe" || true)" = "$2" ] || return 0
    kill "$1" || true
    for i in 1 2 3 4 5; do
        [ "$(readlink "/proc/$1/exe" || true)" = "$2" ] || return 0
        sleep 1
    done
    [ "$(readlink "/proc/$1/exe" || true)" != "$2" ] || fail "Service still running"
}
start_service() {
    owned
    if ! running >/dev/null; then
        nohup "$app/rmucd" serve </dev/null >/dev/null 2>&1 9<&- &
    fi
    for i in 1 2 3 4 5; do
        if [ -S /run/rmuc/bridge.sock ] && running >/dev/null; then return 0; fi
        sleep 1
    done
    fail "Daemon failed to start; installed package can be inspected or removed"
}
'''

def package():
    build = root / "build/tablet"
    files = {name: (build / name).read_bytes()
             for name in [*ui_files, "native/qmldir", "native/librmucnative.so", "rmucd"]}
    for name in [*ui_files, "native/qmldir"]:
        source = root / "tablet/ui" / name if name in ui_files else root / "tablet" / name
        if files[name] != source.read_bytes():
            raise SystemExit(f"Stale {name}. Run scripts/build-tablet.py.")
    files[".rmuc-owner"] = b"rmuc-1\n"
    return archive(files, executables={"rmucd"})


install = r'''
device; lock
absent "$app" && absent "$patch" || fail "An extension already occupies a Universal Clipboard path"
dir /home/root/.local
if absent /home/root/.local/state; then mkdir -m 700 /home/root/.local/state; fi
homefs /home/root/.local/state
absent "$state" || fail "Existing pairing directory requires explicit recovery"
stage=$(mktemp -d "$share/.rmuc-install.XXXXXX")
trap 'if [ -d "$stage" ]; then rm -rf "$stage"; fi' EXIT
cd "$stage"; tar -xzf -; sha256sum -c MANIFEST >/dev/null
cd "$share"; mv "$stage" "$app"
if ! ln "$app/rmuc.qmd" "$patch"; then mv "$app" "$stage"; fail "Patch name collision"; fi
start_service
echo "Installed Universal Clipboard under /home/root and started the unpaired service."
echo "Load the QMD at your next manual XOVI/xochitl activation."
'''
uninstall = r'''
lock; owned; homefs "$qrr"
cd "$app"; sha256sum -c MANIFEST >/dev/null || fail "Package changed; inspect it before removal"
owned_patch
if ! absent "$state"; then homefs "$state"; [ "$(stat -c %a "$state")" = 700 ] || fail "Unexpected state directory"; fi
backup=$(mktemp -d "$share/.rmuc-uninstalled.XXXXXX")
pid=$(running || true)
cd "$share"
mv "$patch" "$backup/disabled.qmd"
if ! mv "$app" "$backup/rmuc"; then mv "$backup/disabled.qmd" "$patch"; exit 1; fi
stop_service "$pid" "$backup/rmuc/rmucd"
if ! absent "$state"; then mv "$state" "$backup/state"; fi
echo "Disabled Universal Clipboard. Package and pairing backup: $backup"
'''
update = r'''
device; lock; owned
cd "$app"; sha256sum -c MANIFEST >/dev/null || fail "Installed package has local changes"
owned_patch
stage=$(mktemp -d "$share/.rmuc-update.XXXXXX")
backup=$(mktemp -d "$share/.rmuc-previous.XXXXXX")
cd "$stage"; tar -xzf -; sha256sum -c MANIFEST >/dev/null; ln rmuc.qmd next-patch
cd "$share"; pid=$(running || true)
# Keep both old artifacts until the new relay has actually started.
ln "$app/rmuc.qmd" "$backup/restore.qmd"
rollback() {
    trap - EXIT
    if [ -d "$backup/rmuc" ]; then
        if [ -d "$app" ]; then
            stop_service "$(running || true)" "$app/rmucd"
            if [ "$patch" -ef "$app/rmuc.qmd" ]; then mv -f "$backup/restore.qmd" "$patch"; fi
            mv "$app" "$stage"
        fi
        mv "$backup/rmuc" "$app"
        if [ -n "$pid" ]; then start_service; fi
    fi
}
trap rollback EXIT
mv "$app" "$backup/rmuc"
mv "$stage" "$app"
mv -f "$app/next-patch" "$patch"
stop_service "$pid" "$backup/rmuc/rmucd"
start_service
trap - EXIT
rm "$backup/restore.qmd"
echo "Updated Universal Clipboard. Previous package: $backup/rmuc"
'''

stage_ui = r'''
device; lock; owned
owned_patch
stage=$(mktemp -d "$share/.rmuc-stage.XXXXXX")
trap 'rm -rf "$stage"' EXIT
cd "$stage"; tar -xzf -; sha256sum -c MANIFEST >/dev/null
for name in rmucd rmuc.qmd native/qmldir .rmuc-owner; do
    cmp -s "$app/$name" "$stage/$name" || fail "UI-only staging requires an identical $name"
done
if cmp -s "$app/MANIFEST" "$stage/MANIFEST"; then
    (cd "$app" && sha256sum -c MANIFEST >/dev/null) || fail "Installed package has local changes"
    echo "This UI is already staged."; exit 0
fi

# Retain a validated full release. The manifest stays at the old release until
# every replacement is ready, so an interrupted transfer can be retried safely.
key=$(sha256sum "$app/MANIFEST" | cut -d' ' -f1)
previous="$share/.rmuc-ui-previous-$key"
if absent "$previous"; then
    (cd "$app" && sha256sum -c MANIFEST >/dev/null) || fail "Installed package has local changes"
    cp -a "$app" "$stage/previous"
    mv "$stage/previous" "$previous"
fi
homefs "$previous"
cmp -s "$previous/MANIFEST" "$app/MANIFEST" || fail "Previous package manifest mismatch"
(cd "$previous" && sha256sum -c MANIFEST >/dev/null) || fail "Previous release has local changes"
ui='native/librmucnative.so ScreenCapture.qml Host.qml Access.qml Settings.qml NotebookEdge.qml ScreenRequest.qml'
for name in $ui; do
    [ -f "$app/$name" ] && [ ! -L "$app/$name" ] || fail "Unexpected UI file: $name"
    cmp -s "$app/$name" "$previous/$name" || cmp -s "$app/$name" "$stage/$name" || fail "Local change to $name"
done
publish_ui() {
    for name in $ui; do
        if ! cmp -s "$app/$name" "$stage/$name"; then
            mv -f "$stage/$name" "$app/$name" || return 1
        fi
    done
    (cd "$app" && sha256sum -c "$stage/MANIFEST" >/dev/null) || return 1
    mv -f "$stage/MANIFEST" "$app/MANIFEST"
}
if ! publish_ui; then
    for name in $ui; do
        if ! cmp -s "$previous/$name" "$app/$name"; then
            ln "$previous/$name" "$stage/restore" && mv -f "$stage/restore" "$app/$name" || fail "Retry stage-ui to finish recovery"
        fi
    done
    fail "Failed to publish UI. Restored previous files."
fi
echo "Staged clipboard UI for the next xochitl launch. Previous release: $previous"
'''

actions = {
    "install": install,
    "update": update,
    "stage-ui": stage_ui,
    "uninstall": uninstall,
    "start": "device; lock; start_service",
    "inspect": r'''device
grep ^IMG_VERSION= /etc/os-release
readlink -f /usr/lib/libQt6Gui.so.6
ls -1 "$qrr"
systemctl is-active xochitl
if running >/dev/null; then echo "Clipboard service running"; fi''',
}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=actions)
    parser.add_argument("--host", default=os.getenv("RM_HOST", "root@remarkable"))
    args = parser.parse_args()
    data = package() if args.action in ("install", "update", "stage-ui") else None
    return run_on_tablet(args.host, prefix + actions[args.action], data)


if __name__ == "__main__":
    raise SystemExit(main())
