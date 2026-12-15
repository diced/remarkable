#!/usr/bin/env python3
"""Stage the Share menu QML and firmware patch. No cross-compiler is needed."""
from pathlib import Path
import sys

root = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(root.parents[1] / "tools/qt-cross"))
from builder import build_directory, copy_ui, target_arch

arch = target_arch(__doc__)
copy_ui(root / "tablet/ui", build_directory(root, arch) / "tablet")
