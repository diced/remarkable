#!/bin/sh
# Requires Qt 6.8+ with Qt Quick Controls, a C++ compiler and pkg-config.
set -eu
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/ui/native"
cp native/qmldir "$tmp/ui/native/"
moc=$(qtpaths6 --query QT_INSTALL_LIBEXECS)/moc
cxx=${CXX:-c++}
qt_flags=$(pkg-config --cflags Qt6Gui Qt6Qml Qt6Network)
qt_libs=$(pkg-config --libs Qt6Gui Qt6Qml Qt6Network)
"$moc" native/status.h -o "$tmp/moc_status.cpp"
"$moc" $qt_flags native/plugin.cpp -o "$tmp/plugin.moc"
set -- -std=c++17 -O1 -fPIC $qt_flags -Inative -I"$tmp"
"$cxx" "$@" -c native/status.cpp -o "$tmp/status.o"
"$cxx" "$@" -c "$tmp/moc_status.cpp" -o "$tmp/meta.o"
"$cxx" "$@" -shared native/plugin.cpp "$tmp/status.o" "$tmp/meta.o" $qt_libs -o "$tmp/ui/native/libtailscalequick.so"
"$cxx" "$@" tests/probe.cpp "$tmp/status.o" "$tmp/meta.o" $qt_libs -o "$tmp/probe"
QT_QPA_PLATFORM=offscreen QT_QUICK_BACKEND=software "$tmp/probe" "$tmp/ui"
