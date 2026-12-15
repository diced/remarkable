#!/bin/sh
# Run in a fresh Linux container with Qt6 Quick, Controls.Basic, Test and development tools.
set -eu
[ -f /.dockerenv ] && [ ! -e /home/root/xovi ] || { echo "Use a disposable test container" >&2; exit 2; }
root=$(pwd)
scratch=$(mktemp -d)
cd "$scratch"
mkdir -p ui/native /home/root/xovi/extensions.d
mkdir -m 700 /run/rmuc
cp "$root"/tablet/ui/*.qml ui/
cp "$root/tablet/native/qmldir" ui/native/
cc -O2 -shared -fPIC "$root/tests/screenshot-framebuffer.c" -o /home/root/xovi/extensions.d/framebuffer-spy.so
moc=/usr/lib/qt6/libexec/moc
native=$root/tablet/native
"$moc" "$native/link.h" -o moc_link.cpp
"$moc" $(pkg-config --cflags Qt6Qml) "$native/plugin.cpp" -o plugin.moc
c++ -std=c++17 -O2 -shared -fPIC -fvisibility=hidden -I. -iquote "$native" "$native/link.cpp" "$native/capture.cpp" "$native/screenshot.cpp" "$native/plugin.cpp" moc_link.cpp \
    $(pkg-config --cflags --libs Qt6Qml Qt6Gui Qt6Network) -ldl -o ui/native/librmucnative.so
"$moc" "$root/tests/screenshot-ui.cpp" -o screenshot-ui.moc
c++ -std=c++17 -O2 -fPIC -I. "$root/tests/screenshot-ui.cpp" $(pkg-config --cflags --libs Qt6Quick Qt6Test Qt6Network) -o screen-test
QT_QPA_PLATFORM=offscreen QT_QUICK_BACKEND=software QSG_RENDER_LOOP=basic ./screen-test "$scratch/ui"
