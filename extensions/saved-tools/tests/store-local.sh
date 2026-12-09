#!/bin/sh
# Local Linux Qt 6 test, with a private home for both QML engines.
set -eu
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/ui/native" "$tmp/home"
cp tablet/native/qmldir "$tmp/ui/native/"
moc=$(qtpaths6 --query QT_INSTALL_LIBEXECS)/moc
qt_flags=$(pkg-config --cflags Qt6Core Qt6Qml)
qt_libs=$(pkg-config --libs Qt6Core Qt6Qml)
"$moc" tablet/native/presets.h -o "$tmp/moc_presets.cpp"
"$moc" $qt_flags tablet/native/plugin.cpp -o "$tmp/plugin.moc"
set -- -std=c++17 -O2 -fPIC -Itablet/native -I"$tmp" $qt_flags
c++ "$@" -shared -fvisibility=hidden tablet/native/plugin.cpp tablet/native/presets.cpp "$tmp/moc_presets.cpp" $qt_libs -o "$tmp/ui/native/libsavedtools.so"
c++ "$@" tests/store.cpp tablet/native/presets.cpp "$tmp/moc_presets.cpp" $qt_libs -o "$tmp/probe"
env HOME="$tmp/home" "$tmp/probe" "$tmp/ui"
