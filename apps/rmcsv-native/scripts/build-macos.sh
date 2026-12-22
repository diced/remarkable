#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
identity=${RMCSV_SIGN_IDENTITY:-}
if [ -z "$identity" ]; then
    config_dir=${XDG_CONFIG_HOME:-$HOME/.config}
    config="$config_dir/rmcsv/signing-identity"
    if [ -f "$config" ]; then
        identity=$(cat "$config")
        [ -n "$identity" ] || { echo "Empty signing identity file" >&2; exit 1; }
    else
        identity=-
    fi
fi

export CARGO_TARGET_DIR="$PWD/target"
cargo build --release --locked --bin rmcsv-native

# Prepare and verify the whole bundle before replacing a usable app.
mkdir -p build
stage=$(mktemp -d "$PWD/build/.package.XXXXXXXX")
out="$PWD/build/rmcsv.app"
cleanup() {
    if [ -d "$stage/previous.app" ] && [ ! -e "$out" ]; then
        mv "$stage/previous.app" "$out" || return 1
    fi
    rm -rf "$stage"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

app="$stage/rmcsv.app"
bundle="$app/Contents"
mkdir -p "$bundle/MacOS" "$bundle/Resources"
cp assets/Info.plist "$bundle/Info.plist"
if [ -f ../rmcsv-ios/AppIcon.icon/icon.json ] && xcrun --find ictool >/dev/null 2>&1; then
    # Reuse the layered iOS artwork. Scope only the staged copy to macOS.
    icon="$stage/AppIcon.icon"
    cp -R ../rmcsv-ios/AppIcon.icon "$icon"
    plutil -replace supported-platforms.squares -json '["macOS"]' "$icon/icon.json"
    macos=$(plutil -extract LSMinimumSystemVersion raw -o - "$bundle/Info.plist")
    xcrun --sdk macosx actool "$icon" --compile "$bundle/Resources" \
        --platform macosx --target-device mac --minimum-deployment-target "$macos" \
        --app-icon AppIcon --standalone-icon-behavior all \
        --output-partial-info-plist "$stage/icon.plist" --output-format human-readable-text
    /usr/libexec/PlistBuddy -c "Merge '$stage/icon.plist'" "$bundle/Info.plist"
else
    echo "Building a static icon from assets/Icon.svg." >&2
    cargo build --release --locked --example icon
    mkdir "$stage/Icon.iconset"
    target/release/examples/icon "$stage/Icon.iconset"
    iconutil -c icns -o "$bundle/Resources/Icon.icns" "$stage/Icon.iconset"
    plutil -insert CFBundleIconFile -string Icon.icns "$bundle/Info.plist"
fi
install -m 755 target/release/rmcsv-native "$bundle/MacOS/"
sh scripts/build-macos-link.sh "$bundle/MacOS/rmcsv-link" "$(lipo -archs "$bundle/MacOS/rmcsv-native")"
codesign --force --sign "$identity" "$bundle/MacOS/rmcsv-link"
codesign --force --sign "$identity" "$app"
codesign --verify --deep --strict "$app"

if [ -e "$out" ]; then
    current=$(plutil -extract CFBundleIdentifier raw -o - "$out/Contents/Info.plist")
    expected=$(plutil -extract CFBundleIdentifier raw -o - "$bundle/Info.plist")
    if [ "$current" != "$expected" ] || [ -L "$out" ]; then
        echo "Refusing to replace an unrelated bundle at $out" >&2
        exit 1
    fi
    mv "$out" "$stage/previous.app"
fi
mv "$app" "$out"
echo "Built $out"
