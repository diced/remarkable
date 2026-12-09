#!/usr/bin/env python3
"""Build the clipboard service, Qt bridge, and offscreen probe."""
import os
from pathlib import Path
import subprocess as sp
import sys

root = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(root.parents[1] / "tools/qt-cross"))
from builder import build_directory, build_native, copy_ui, target_arch

arch = target_arch(__doc__)
out = build_directory(root, arch) / "tablet"
out.mkdir(parents=True, exist_ok=True)
go_target = {"GOARCH": "arm", "GOARM": "7"} if arch == "armhf" else {"GOARCH": "arm64"}
sp.run(["go", "build", "-trimpath", "-ldflags=-s -w", "-o", out / "rmucd", "./tablet/daemon"],
       cwd=root, env=dict(os.environ, GOOS="linux", CGO_ENABLED="0", **go_target), check=True)
build_native(root, arch, "tablet/native/build.sh", ["tablet", "tests"],
             ["tablet/native/librmucnative.so", "tablet/native/qmldir", "qtprobe"])
copy_ui(root / "tablet/ui", out)
