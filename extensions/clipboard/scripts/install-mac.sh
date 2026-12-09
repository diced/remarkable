#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
source_app=build/RMClipboard.app
codesign --verify --deep --strict "$source_app"
parent="$HOME/Applications"
dest="$parent/RMClipboard.app"
mkdir -p "$parent"
if [ -e "$dest" ] || [ -L "$dest" ]; then
    echo "An application already occupies $dest" >&2
    exit 1
fi
stage=$(mktemp -d "$parent/.rmclipboard-install.XXXXXXXX")
trap 'rm -rf "$stage"' EXIT
/usr/bin/ditto "$source_app" "$stage/RMClipboard.app"
codesign --verify --deep --strict "$stage/RMClipboard.app"
/bin/mv -n "$stage/RMClipboard.app" "$parent/"
if [ -e "$stage/RMClipboard.app" ]; then
    echo "An application already occupies $dest" >&2
    exit 1
fi
echo "$dest"
