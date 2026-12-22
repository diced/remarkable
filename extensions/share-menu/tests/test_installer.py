"""Check the Share menu prerequisite against synthetic Qt method tables."""
from pathlib import Path
import runpy
import subprocess
import tempfile
import unittest


CHECK = runpy.run_path(Path(__file__).resolve().parents[1] / "scripts/device.py")["CLIPBOARD_CHECK"]
FIXTURE = """
set -eu
share=$1
trusted=$2
fail() { echo "$1" >&2; exit 1; }
owned() { [ "$1" = rmuc ] && [ "$trusted" = yes ] || fail "Not owned"; }
"""


class InstallerTest(unittest.TestCase):
    def check(self, methods, trusted="yes"):
        with tempfile.TemporaryDirectory() as tmp:
            if methods is not None:
                bridge = Path(tmp) / "rmuc/native/librmucnative.so"
                bridge.parent.mkdir(parents=True)
                bridge.write_bytes(b"\0".join([b"Link", *methods, b""]))
            return subprocess.run(["sh", "-c", FIXTURE + CHECK, "fixture", tmp, trusted],
                                  capture_output=True, text=True)

    def test_both_capture_methods_required(self):
        self.assertEqual(self.check([b"sendPage", b"requestPage"]).returncode, 0)
        for methods in ([], [b"sendPage"], [b"requestPage"], [b"sendPage", b"requestPagePreview"]):
            with self.subTest(methods=methods):
                result = self.check(methods)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("Update Universal Clipboard", result.stderr)

    def test_missing_or_unowned_clipboard(self):
        self.assertIn("Install Universal Clipboard", self.check(None).stderr)
        result = self.check([b"requestPage", b"sendPage"], trusted="no")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Not owned", result.stderr)


if __name__ == "__main__":
    unittest.main()
