#!/usr/bin/env python3
"""Build the Saved Tools notebook extension for the selected ARM architecture."""
from pathlib import Path
import sys

root = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(root.parents[1] / "tools/qt-cross"))
from builder import build_directory, build_native, copy_ui, target_arch

arch = target_arch(__doc__)
build_native(root, arch, "tablet/native/build.sh", ["tablet"],
             ["tablet/native/libsavedtools.so", "tablet/native/qmldir"])
copy_ui(root / "tablet/ui", build_directory(root, arch) / "tablet")
