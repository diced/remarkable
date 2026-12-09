#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
identity=${RMUC_SIGN_IDENTITY:--}
if [ -z "${RMUC_SIGN_IDENTITY:-}" ]; then
    config="${XDG_CONFIG_HOME:-$HOME/.config}/rmclipboard/signing-identity"
    if [ -f "$config" ]; then
        identity=$(cat "$config")
        if [ -z "$identity" ]; then
            echo "The signing identity file is empty: $config" >&2
            exit 1
        fi
    fi
fi

swift build -c release
bin=$(swift build -c release --show-bin-path)
app=build/RMClipboard.app
mkdir -p "$app/Contents/MacOS"
install -m 755 "$bin/RMClipboard" "$app/Contents/MacOS/RMClipboard"
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "$app/Contents/MacOS/rmuc-link" ./cmd/rmuc-link
install -m 644 mac/Info.plist "$app/Contents/Info.plist"
codesign --force --sign "$identity" "$app/Contents/MacOS/rmuc-link"
codesign --force --sign "$identity" "$app"
codesign --verify --deep --strict "$app"
echo "$app"
