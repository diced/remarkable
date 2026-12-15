#!/usr/bin/env python3
"""Check an RM2 firmware image, native API and compatibility with installed QMDs. Python 3.14+."""
import argparse
from compression import zstd
import hashlib
from pathlib import Path
import re
import struct
import subprocess as sp
import tempfile

root = Path(__file__).resolve().parents[1]
digest = "dec257e07b443685a612a058119a88ede6dcba5365b81e265180785851ada6cc"
# Offsets of length-prefixed zstd resources, valid only with the verified digest.
frames = {
    "qml/device/view/main/MainView.qml": 16484670,
    "qml/device/view/documentview/DeviceSceneView.qml": 16575573,
    "qml/device/view/documentview/NotificationBar.qml": 16568080,
    "qml/device/view/documentview/DocumentView.qml": 16607150,
    "qml/device/view/documentview/TextSelectionMenu.qml": 16627110,
    "qml/device/view/documentview/PartitionSelectGesture.qml": 16566766,
    "qml/common/SceneSelectionHandler.qml": 16708316,
    "qml/common/SelectionPreview.qml": 16703292,
    "qml/device/view/navigator/Sidebar.qml": 16647396,
    "qt/qml/xofm/libs/toolbar/qml/Toolbar.qml": 20038272,
    "qt/qml/xofm/libs/toolbar/qml/ShareMenu.qml": 20026596,
    "qt/qml/xofm/libs/toolbar/qml/ToolLoader.qml": 20029409,
    "qt/qml/xofm/libs/toolbar/qml/WritingTool.qml": 20047891,
    "qt/qml/xofm/modules/settings/qml/QuickSettingsWindow.qml": 17116010,
    "qt/qml/xofm/modules/settings/qml/quicksettings/ToggleColumn.qml": 17120653,
    "qt/qml/xofm/modules/settings/qml/quicksettings/ToggleGrid.qml": 17120873,
}

def meta_table(image, strings, meta):
    def u(i):
        return struct.unpack_from("<I", image, meta + 4*i)[0]
    def text(i):
        off, n = struct.unpack_from("<II", image, strings + 8*i)
        return image[strings+off:strings+off+n].decode()
    def typename(n):
        return text(n & 0x7fffffff) if n >> 31 else {43:"void", 10:"QString", 6:"double"}.get(n, str(n))
    assert u(0) == 13
    return u, text, typename


def methods(image, strings, meta):
    u, text, typename = meta_table(image, strings, meta)
    for j in range(u(4)):
        a = u(5) + 6*j
        params = u(a+2)
        yield (text(u(a)), typename(u(params)), tuple(typename(u(params+k+1)) for k in range(u(a+1))))

def verify_capture_abi(image):
    # xochitl's ELF32 GNU build ID and the native Qt property the bridge reads.
    build_id = bytes.fromhex("d5babe9a065d541e38c8a631ad7dab372b6c6817")
    assert image[0x194:0x1b8] == struct.pack("<III", 4, len(build_id), 3) + b"GNU\0" + build_id
    u, text, typename = meta_table(image, 0xffb008, 16756272)
    assert text(u(1)) == "Clipboard"
    properties = {text(u(i)): typename(u(i+1)) for i in range(u(7), u(7) + 5*u(6), 5)}
    assert properties["items"] == "QList<std::shared_ptr<SceneItem>>"

    def word(offset):
        return struct.unpack_from("<I", image, offset)[0]

    # The snippet producer clones the SceneImageItem before emitting the
    # clipboard list. The clone and destructor use the same QImage member.
    assert word(0x5973e0) == 0xe5933008  # ldr r3, [r3, #8] from the vtable
    assert word(0x1629468 + 8) == 0xc2de04  # SceneImageItem clone
    assert word(0xc2df48) == 0xe28510c4  # add r1, r5, #0xc4 (clone source)
    assert word(0x1629468) == 0x5a553c  # SceneImageItem destructor
    assert word(0x5a5568) == 0xe28400c4  # add r0, r4, #0xc4 (destructor)
    # Native cache read at +0x0c from that member checks a byte with acquire ordering.
    assert word(0xbab5d0) == 0xe5d3300c  # ldrb r3, [r3, #12]
    assert word(0xbab5d4) == 0xf57ff05b  # dmb ish


def fetch_firmware(host, work):
    ssh = ["ssh", "-oBatchMode=yes", "-oStrictHostKeyChecking=yes", "-oConnectTimeout=8", "--", host]
    base = "/home/root/xovi/exthome/qt-resource-rebuilder/"
    def fetch(path):
        return sp.check_output([*ssh, "cat " + path])

    image = fetch("/usr/bin/xochitl")
    hashtab = work / "hashtab"
    hashtab.write_bytes(fetch(base + "hashtab"))
    others = []
    names = sp.check_output([*ssh, "ls -1 " + base], text=True).splitlines()
    for name in names:
        if name == "rmuc.qmd" or not name.endswith(".qmd"):
            continue
        if not re.fullmatch(r"[a-zA-Z0-9_.-]+", name):
            raise SystemExit("Unexpected patch name")
        patch = work / name
        patch.write_bytes(fetch(base + name))
        others.append(patch)
    return image, hashtab, others


def verify_native_api(image):
    if hashlib.sha256(image).hexdigest() != digest:
        raise SystemExit("Unsupported executable")
    verify_capture_abi(image)
    controller = set(methods(image,0x1008e84,16805912))
    assert ("insertImageFileAsSceneItem","void",("QUrl","QPointF")) in controller
    assert ("createImageSnippetFromStroke","void",("Line","double")) in controller
    assert ("snippetCopied","void",("QList<std::shared_ptr<SceneItem>>",)) in controller
    assert ("image","QImage",()) in set(methods(image,0x1004318,16794160))
    assert ("textString","QString",()) in set(methods(image,0xffb008,16756272))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    source = parser.add_mutually_exclusive_group()
    source.add_argument("--host", default="root@remarkable", help="Tablet SSH destination (default: root@remarkable)")
    source.add_argument("--image", type=Path, help="Use a local xochitl executable for offline verification")
    parser.add_argument("--hashtab", type=Path, help="Local firmware hashtab, required with --image")
    parser.add_argument("--installed-patches", type=Path, help="Optional directory of local QMDs to check alongside Clipboard")
    parser.add_argument("--qmldiff", default="qmldiff")
    args = parser.parse_args()
    if bool(args.image) != bool(args.hashtab):
        parser.error("--image and --hashtab must be supplied together")
    if args.installed_patches and not args.image:
        parser.error("--installed-patches requires --image and --hashtab")
    if args.installed_patches and not args.installed_patches.is_dir():
        parser.error("--installed-patches must point to a directory")

    ours = root / "tablet/ui/rmuc.qmd"
    with tempfile.TemporaryDirectory() as tmp:
        d = Path(tmp)
        if args.image:
            image = args.image.read_bytes()
            ht = args.hashtab
            others = []
            if args.installed_patches:
                others = [patch for patch in sorted(args.installed_patches.glob("*.qmd"))
                          if patch.name != ours.name]
        else:
            image, ht, others = fetch_firmware(args.host, d)
        names = {p.name for p in others}
        verify_native_api(image)
        for name, pos in frames.items():
            n = struct.unpack_from(">I",image,pos-4)[0]
            out = d / "src" / name
            out.parent.mkdir(parents=True, exist_ok=True)
            out.write_bytes(zstd.decompress(image[pos:pos+n]))
        def apply(name, version, patches):
            dest = d / name
            result = sp.run([args.qmldiff,"apply-diffs","--version",version,"--hashtab",ht,d/"src",dest,*patches],
                            capture_output=True, text=True)
            if result.returncode or re.search(r"(?i)could not locate|traverse failed|\bpanic",result.stderr):
                raise SystemExit("QMD application failed: "+result.stderr[-1200:])
            return dest
        baseline = apply("baseline", "3.29.2.1", others) if others else d / "src"
        orders = [("first", [ours, *others]), ("last", [*others, ours])] if others else [("only", [ours])]
        for name, order in orders:
            dest = apply(name,"3.29.2.1",order)
            for path, needles in {
                "MainView.qml":["id: rmucHost","id: rmucLibraryEdge","rmucLibraryEdge.active","root.windowLayout.contains"],
                "DeviceSceneView.qml":["selectionHandler.rmucExport(false)","onRmucPasteRequested", "link.pasteImage(root.controller, scenePosition)", "partSelect.initialPos", "rmucScene: root",
                                       "(root.notePage || root.document.fileType === Document.Pdf)", "root.status === SceneView.Active && !root.pageError",
                                       "rmucCanPasteImage: root.rmucCanPasteImage", "if (!root.rmucCanPasteImage)", "isLayerVisible(root.controller.currentLayer)"],
                "DocumentView.qml":["sceneView.rmucPasteImage(rmucDocument.link)", "link.incomingID !== offeredID",
                                    "root.visible && sceneView.rmucCanPasteImage ? link.incomingID", "id: rmucNotebookEdge","root.windowNavigator.open",
                                    "rmucDocument.link.sendCapture(Clipboard,true)", "Clipboard.lastCopiedType === Clipboard.Items",
                                    "function onItemsChanged(){rmucDocument.hasCapture=false;",
                                    "function onTextChanged(){rmucDocument.hasCapture=false;"],
                "NotificationBar.qml":["import ark.controls 1.0 as ArkControls", "id: rmucSendButton",
                                       "onClicked:root.rmucSendCapture()", 'qsTr("Clear clipboard")',
                                       "root.clipboardActionClicked()", "visible: root.rmucCanSendCapture"],
                "TextSelectionMenu.qml":["id: rmucPasteAtCursor", "root.rmucScene.rmucCanPasteImage"],
                "PartitionSelectGesture.qml":["id: rmucPasteImage", "gestureHandler.rmucCanPasteImage && !!rmucHold.item"],
                "SceneSelectionHandler.qml":["id: rmucSendSelection","id: rmucSelectionBackground","id: rmucBackgroundSwatch","id: rmucBackgroundCaption","selectionPreview.image.image()"],
                "Sidebar.qml":["id: rmucSettings"]
            }.items():
                src = next(dest.rglob(path)).read_text()
                flat = re.sub(r"\s","",src)
                for needle in needles:
                    if re.sub(r"\s","",needle) not in flat: raise SystemExit(f"Missing {needle} in {path}")
                if path == "DocumentView.qml":
                    # A desktop PNG is independent of the notebook clipboard. Its handler
                    # must run before the stock branch that can enter text mode.
                    assert ("functionpasteFromShortcut(actionType){if(rmucDocument.imageID){"
                            "sceneView.rmucPasteImage(rmucDocument.link);return;}"
                            "if(Clipboard.lastCopiedType===Clipboard.Items&&Clipboard.hasItems){") in flat
                    assert 'documentViewTools.selectionPen.tool=Line.SelectionTool;documentViewTools.activeTool="selection";toolbar.selectSelection();' in flat[flat.index("onRmucSelectForImagePaste:"):]
                    begin = flat.index("functiononSnippetCopied(items){")
                    end = flat.index("functiononItemsBoundingRectChanged()", begin)
                    capture = flat[begin:end]
                    for native_action in ("Clipboard.items=items", "sceneView.showSnippetCaptureFeedback()",
                                          "documentViewTools.forceMoveTool=true"):
                        assert capture.count(native_action) == 1, native_action
                    assigned = capture.index("Clipboard.items=items")
                    ready = capture.index("rmucDocument.hasCapture=Clipboard.hasItems")
                    sent = capture.index("link.sendCapture(Clipboard,false)")
                    assert assigned < ready < sent
                    assert "link.automatic&&link.paired&&!link.paused" in capture[:sent]
                    assert "cloneAddAndSelectItems(sceneController.currentLayer,Clipboard.items,1/sceneView.defaultScale,snapped)" in flat
                if path == "DeviceSceneView.qml":
                    paste = flat[flat.index("functionrmucPasteImage("):]
                    assert paste.index("root.rmucSelectForImagePaste()") < paste.index("link.pasteImage(root.controller,scenePosition)")
                if path=="DeviceSceneView.qml" and flat.count("selectionHandler.rmucExport(false)")!=2:
                    raise SystemExit("Copy and Cut hooks required")
            for path in frames:
                if "quicksettings/" in path:
                    # qmldiff only writes QML targeted by the supplied patches.
                    reference = baseline / path
                    stock = (reference if reference.is_file() else d / "src" / path).read_text()
                    updated = (dest/path).read_text()
                    assert "rmucScreenToMac" in updated
                    if "tailscale-quick.qmd" in names and "tailscaleQuickTile" in stock:
                        assert updated.count("tailscaleQuickTile") == stock.count("tailscaleQuickTile") == 1
                    if "quickSettingsScreenshot.qmd" in names:
                        # Both stock screenshot handlers and their capture arguments survive either load order.
                        assert updated.count("takeScreenshot") == stock.count("takeScreenshot") == 2
                        for capture in ("/home/root/screenshots,100","/home/root/screenshots,5000"):
                            assert capture in updated
            sidebar = next(dest.rglob("Sidebar.qml")).read_text()
            if "rmticktick-tasks.qmd" in names: assert "rmTickTickTasks" in sidebar
        unsupported = apply("other","3.29.2.2",[ours])
        # QMLDiff can omit untouched resources. Every resource it emits for
        # unsupported firmware must still match the original byte for byte.
        for output in unsupported.rglob("*.qml"):
            assert output.read_bytes() == (d / "src" / output.relative_to(unsupported)).read_bytes(), output.name
    firmware_source = "local" if args.image else "live"
    patches = "both patch orders" if others else "standalone patch"
    print(f"Verified {firmware_source} firmware, native clipboard signatures, all QMD targets, {patches} and version guard.")
if __name__ == "__main__": main()
