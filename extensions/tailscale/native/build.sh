#!/bin/sh
set -eu
obj=build/objects
out=build/tablet/native
mkdir -p "$obj" "$out"
cxx=$QT_TRIPLET-g++
qt=/opt/qt/usr/include/$QT_TRIPLET/qt6
lib=/opt/qt/usr/lib/$QT_TRIPLET
moc=/usr/lib/qt6/libexec/moc
"$moc" native/status.h -o "$obj/moc_status.cpp"
"$moc" -I"$qt" -I"$qt/QtQml" -I"$qt/QtCore" native/plugin.cpp -o "$obj/plugin.moc"
set -- -std=c++17 -O2 -Wno-psabi -fPIC -I"$qt" -I"$qt/QtCore" -I"$qt/QtNetwork" -I"$qt/QtGui" -I"$qt/QtQml" -I"$obj" -Inative
"$cxx" "$@" -shared -fvisibility=hidden native/status.cpp "$obj/moc_status.cpp" native/plugin.cpp -L"$lib" -lQt6Qml -lQt6Network -lQt6Core -o "$out/libtailscalequick.so"
cp native/qmldir "$out/qmldir"
"$cxx" "$@" tests/probe.cpp native/status.cpp "$obj/moc_status.cpp" -L"$lib" -Wl,--allow-shlib-undefined -lQt6Qml -lQt6Gui -lQt6Network -lQt6Core -o build/probe
