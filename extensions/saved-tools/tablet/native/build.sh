#!/bin/sh
set -eu
obj=build/objects
out=build/tablet/native
mkdir -p "$obj" "$out"
cxx=$QT_TRIPLET-g++
qt=/opt/qt/usr/include/$QT_TRIPLET/qt6
lib=/opt/qt/usr/lib/$QT_TRIPLET
moc=/usr/lib/qt6/libexec/moc
"$moc" tablet/native/presets.h -o "$obj/moc_presets.cpp"
"$moc" -I"$qt" -I"$qt/QtQml" -I"$qt/QtCore" tablet/native/plugin.cpp -o "$obj/plugin.moc"
set -- -std=c++17 -O2 -Wno-psabi -fPIC -I"$qt" -I"$qt/QtCore" -I"$qt/QtQml" -I"$obj" -Itablet/native
"$cxx" "$@" -shared -fvisibility=hidden tablet/native/presets.cpp "$obj/moc_presets.cpp" tablet/native/plugin.cpp -L"$lib" -lQt6Qml -lQt6Core -o "$out/libsavedtools.so"
cp tablet/native/qmldir "$out/qmldir"
