#!/usr/bin/env python3
"""Apply the Saved Tools QMD against the real 3.29.2.1 resources on the Mac (Python 3.14+)."""
import argparse
from compression import zstd
import hashlib
from pathlib import Path
import re
import struct
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[1]
TOOLBAR = "qt/qml/xofm/libs/toolbar/qml/"
DOC = "qml/device/view/documentview/"
# Start of each length-prefixed RCC entry's zstd stream in this exact ELF.
RESOURCES = {
    TOOLBAR + "Toolbar.qml": 20038272,
    TOOLBAR + "ToolLoader.qml": 20029409,
    TOOLBAR + "ToolbarTool.qml": 20024396,
    TOOLBAR + "PrimaryPenMenu.qml": 20030347,
    TOOLBAR + "SecondaryPenMenu.qml": 20022223,
    TOOLBAR + "PenTool.qml": 20037892,
    TOOLBAR + "WritingTool.qml": 20047891,
    TOOLBAR + "ShareMenu.qml": 20026596,
    DOC + "DeviceSceneView.qml": 16575573,
    DOC + "DocumentView.qml": 16607150,
    DOC + "TextSelectionMenu.qml": 16627110,
    DOC + "NotificationBar.qml": 16568080,
    DOC + "PartitionSelectGesture.qml": 16566766,
    "qml/common/SceneSelectionHandler.qml": 16708316,
    "qml/device/view/main/MainView.qml": 16484670,
    "qml/device/view/navigator/Sidebar.qml": 16647396,
    "qt/qml/xofm/modules/settings/qml/quicksettings/ToggleColumn.qml": 17120653,
    "qt/qml/xofm/modules/settings/qml/quicksettings/ToggleGrid.qml": 17120873,
}

def extract(image, src):
    data = image.read_bytes()
    if hashlib.sha256(data).hexdigest() != "dec257e07b443685a612a058119a88ede6dcba5365b81e265180785851ada6cc":
        raise ValueError("Unsupported xochitl executable")
    for name, offset in RESOURCES.items():
        dest = src / name
        dest.parent.mkdir(parents=True, exist_ok=True)
        n, = struct.unpack_from(">I", data, offset - 4)
        dest.write_bytes(zstd.decompress(data[offset:offset+n]))

def verify_attached_properties(out):
    # This tablet's Qt Quick build omits the Accessible attached object. A
    # desktop engine accepts its assignments, but xochitl rejects the scene.
    for path in [*out.rglob("*.qml"), *(ROOT / "tablet/ui").glob("*.qml")]:
        for number, line in enumerate(path.read_text().splitlines(), start=1):
            if re.search(r"(?:^|[;{])\s*Accessible\s*\.\s*\w+\s*:", line):
                raise ValueError(f"{path.name}:{number}: Accessible attached properties are unavailable on 3.29.2.1")


def verify(out):
    toolbar = (out / (TOOLBAR + "Toolbar.qml")).read_text()
    writing = (out / (TOOLBAR + "WritingTool.qml")).read_text()
    scene = (out / (DOC + "DeviceSceneView.qml")).read_text()
    assert "savedToolsEntries" in toolbar and "SavedPen.qml" in toolbar and "savedSlotLoader" in toolbar
    assert "saveWritingTool" not in writing
    assert writing.count('objectName: "removeSavedWritingTool"') == 2
    assert "addWritingTool" not in toolbar
    assert re.search(r"(?m)^WritingTool\s*\{", (ROOT / "tablet/ui/SavedPen.qml").read_text())
    assert "documentViewTools.activePen." not in scene
    for suffix in ("tool", "color", "colorCode", "thickness", "snapHighlighterToText"):
        assert "root.savedToolsEffectivePen." + suffix in scene, suffix
    assert re.search(r"/\s*root\.penScale", scene)
    doc = (out / (DOC + "DocumentView.qml")).read_text()
    paste = doc.index("if (toolbar.selectedPen?.savedToolsPreset)")
    assert paste < doc.index('toolbar.selectPen("primary")', paste) < doc.index("documentViewTools.primaryPen.tool = Line.SelectionTool", paste)
    assert re.search(r"penTool\?\.savedToolsPreset\s*&&\s*sceneView\.textMode\)\s*root\.exitTextMode\(false\)", doc)
    for token in ["editingTools", "secondaryTools", "hideShowButton", "showableToolsCount"]:
        assert token in toolbar
    for token in ["colorModel", "thicknessModel", "penToolSelected", "highlighterSnapToTextSelected"]:
        assert token in writing

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--image", type=Path, required=True)
    parser.add_argument("--hashtab", type=Path, required=True)
    parser.add_argument("--qmldiff", default="qmldiff")
    parser.add_argument("--installed-patches", type=Path, help="Directory containing the tablet's existing QMDs")
    parser.add_argument("--output", type=Path, help="Fresh output directory for the offscreen integration test")
    args = parser.parse_args()
    patch = ROOT / "tablet/ui/saved-tools.qmd"
    others = [f for f in sorted(args.installed_patches.glob("*.qmd")) if f.name != patch.name] if args.installed_patches else []
    with tempfile.TemporaryDirectory() as tmp:
        work = Path(tmp)
        src = work / "src"
        extract(args.image, src)
        def apply(out, version, files):
            p = subprocess.run([args.qmldiff, "apply-diffs", "--version", version, "--hashtab", args.hashtab,
                                src, out, *files], text=True, capture_output=True)
            if p.returncode or re.search(r"could not locate|traverse failed|panic", p.stderr, re.I):
                raise RuntimeError(p.stderr or "Failed to apply Saved Tools")
        solo = args.output or work / "only"
        if solo.exists():
            raise ValueError("Output must be a new directory")
        apply(solo, "3.29.2.1", [patch])
        verify_attached_properties(solo)
        verify(solo)
        if others:
            baseline = work / "baseline"
            apply(baseline, "3.29.2.1", others)
            for key, order in [("first", [patch, *others]), ("last", [*others, patch])]:
                target = work / key
                apply(target, "3.29.2.1", order)
                verify(target)
                for file in baseline.rglob("*.qml"):
                    rel = file.relative_to(baseline)
                    stock = (src / rel).read_text()
                    # Preserve installed extension object IDs, including shared scene hooks.
                    new_ids = set(re.findall(r"\bid\s*:\s*(\w+)", file.read_text())) - set(re.findall(r"\bid\s*:\s*(\w+)", stock))
                    combined = (target / rel).read_text()
                    assert all(re.search(r"\bid\s*:\s*" + re.escape(i) + r"\b", combined) for i in new_ids), rel
        other_version = work / "other-version"
        apply(other_version, "3.29.2.2", [patch])
        for file in other_version.rglob("*.qml"):
            assert file.read_bytes() == (src / file.relative_to(other_version)).read_bytes()
    print("Verified the supported firmware, both patch orders and the version guard.")

if __name__ == "__main__":
    main()
