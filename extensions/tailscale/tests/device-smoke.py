#!/usr/bin/env python3
"""Exercise the ARM plugin with fixture peers, then read Vellum's live status."""
import argparse
import os
from pathlib import Path
import sys

root = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(root.parents[1] / "tools"))
from tablet_compat import run_on_tablet
from tablet_package import archive

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("--host", default=os.getenv("RM_HOST", "root@remarkable"))
args = parser.parse_args()
remote = r'''
set -eu
umask 077
stage=$(mktemp -d /home/root/.local/share/.tailscale-quick-test.XXXXXX)
trap 'rm -rf "$stage"' EXIT
cd "$stage"
tar -xzf -
sha256sum -c MANIFEST >/dev/null
export QT_QPA_PLATFORM=offscreen QT_QUICK_BACKEND=software XDG_RUNTIME_DIR="$stage"
./probe "$stage"
./probe "$stage" --live
'''
build = root / "build"
files = {name: (build / "tablet" / name).read_bytes()
         for name in ("native/qmldir", "native/libtailscalequick.so")}
files["probe"] = (build / "probe").read_bytes()
raise SystemExit(run_on_tablet(args.host, remote, archive(files, executables=("probe",))))
