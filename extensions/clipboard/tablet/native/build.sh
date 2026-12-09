#!/bin/sh
set -eu
out=build/tablet
obj=build/qt-objects
mkdir -p "$out/native" "$obj"
cxx=$QT_TRIPLET-g++
qt=/opt/qt/usr/include/$QT_TRIPLET/qt6
lib=/opt/qt/usr/lib/$QT_TRIPLET
moc=/usr/lib/qt6/libexec/moc
"$moc" tablet/native/link.h -o "$obj/moc_link.cpp"
"$moc" -I"$qt" -I"$qt/QtQml" -I"$qt/QtCore" tablet/native/plugin.cpp -o "$obj/plugin.moc"
set -- -std=c++17 -O2 -fPIC -fvisibility=hidden -I"$qt" -I"$qt/QtCore" -I"$qt/QtGui" -I"$qt/QtQml" -I"$qt/QtNetwork" -I"$obj" -iquote tablet/native
"$cxx" "$@" -shared tablet/native/link.cpp tablet/native/capture.cpp tablet/native/screenshot.cpp tablet/native/plugin.cpp "$obj/moc_link.cpp" -L"$lib" -lQt6Qml -lQt6Network -lQt6Gui -lQt6Core -ldl -o "$out/native/librmucnative.so"
cp tablet/native/qmldir "$out/native/"
if [ -f tests/qtprobe.cpp ]; then
    "$moc" tests/qtprobe.cpp -o "$obj/qtprobe.moc"
    "$cxx" "$@" tests/qtprobe.cpp -L"$lib" -Wl,--allow-shlib-undefined -lQt6Qml -lQt6Gui -lQt6Core -o build/qtprobe
fi
