#!/usr/bin/env python3
"""Run with PySide6 6.10.3 against verify-patch.py --output. Uses a private Qt window."""
import argparse
import os
from pathlib import Path
import re
import tempfile
import time

os.environ["QT_QPA_PLATFORM"] = "offscreen"
os.environ["QT_QUICK_BACKEND"] = "software"
from PySide6.QtCore import QObject, QUrl
from PySide6.QtGui import QGuiApplication
from PySide6.QtQml import QQmlComponent, QQmlEngine
from PySide6.QtQuick import QQuickItem, QQuickWindow
from PySide6.QtTest import QTest

ROOT = Path(__file__).resolve().parents[1]
BASE = "qt/qml/xofm/libs/toolbar/qml/"
IMPORTS = "import QtQuick\nimport QtQuick.Layouts\n"

def block(source, pattern):
    match = re.search(pattern, source)
    if not match:
        raise ValueError(f"Missing firmware block {pattern}")
    start = source.index("{", match.start())
    depth = 1
    # The input is the QMD compiler's normalized firmware QML.
    tokens = re.compile(r"""/\*.*?\*/|//[^\n]*|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[{}]""", re.S)
    for token in tokens.finditer(source, start + 1):
        if token[0] == "{": depth += 1
        if token[0] == "}": depth -= 1
        if depth == 0: return source[match.start():token.end()]
    raise ValueError(f"Unclosed firmware block {pattern}")

def fixtures(work, applied):
    def qml(name, body): (work / (name + ".qml")).write_text(IMPORTS + body + "\n")
    toolbar = (applied / BASE / "Toolbar.qml").read_text()
    writing = (applied / BASE / "WritingTool.qml").read_text()
    scene = (applied / "qml/device/view/documentview/DeviceSceneView.qml").read_text()
    saved = (ROOT / "tablet/ui/SavedPen.qml").read_text()
    def local(source):
        source = re.sub(r"^import (com\.remarkable|ark\.|xofm\.).*?$", "", source, flags=re.M)
        return source.replace("ArkControls.", "")

    (work / "SavedPen.qml").write_text(local(saved))
    # Run the patched firmware's actual grids, buttons, validation, selection and
    # edit handlers. Supply lightweight equivalents for its proprietary models.
    writing = local(writing).replace("import QtQuick.Controls", "")
    writing = writing.replace(block(writing, r"content:\s*Item\s*\{"), "content: Item {}")
    writing = writing.replace(block(writing, r"toolTip:\s*ToolTip\s*\{"), "")
    writing = writing.replace(block(writing, r"Epaper\.ScreenModeItem\s*\{"), "")
    writing = re.sub(r"penToolTip\.OnboardingStateProp\.completed\s*=\s*true;", "return;", writing)
    writing = re.sub(r"OnboardingManager\.getCompletedForKey\([^)]*\)", "true", writing)
    (work / "WritingTool.qml").write_text(writing)
    qml("FoldoutItem", """Item { property string label; property string iconSource; property bool topDivider
        property bool selected; signal clicked(); signal pressed(); implicitWidth: 112; implicitHeight: 56 }""")
    qml("FoldoutGridItem", """FoldoutItem { property Item iconComponent; property Item contentItem: Row{} }""")
    qml("ColorSwatch", """Item { property int size; property color borderColor; property color color
        property string duoColor; property real duoOpacity; property int borderWidth }""")
    qml("FoldoutSectionHeader", "Item { property string label; implicitHeight: 40 }")
    qml("FoldoutDivider", "Item { implicitHeight: 2 }")
    qml("FoldoutGrid", "GridLayout { property bool extraPadding: false }")
    qml("FoldoutToggle","""FoldoutItem { property Item contentItem; property bool checked
        property var lStyle: ({fill:"black",typography:0}) }""")
    qml("Label", "Text {property var typography}")
    qml("Line", """QtObject { enum Constants { Highlighter = 6, Highlighterv2 = 7, ArgbCode = 9 } }""")
    qml("PenToolModel", """ListModel {
        ListElement {tool:2;displayName:"Fineliner";iconPath:"pen2"}
        ListElement {tool:3;displayName:"Marker";iconPath:"pen3"}
        ListElement {tool:7;displayName:"Highlighter";iconPath:"pen7"}
        function columns(){return 3}
        function defaultTool(){return 2}
        function isValidTool(t){return t===2 || t===3 || t===7}
        function iconForTool(t){return "pen"+t}
        function translationContext(){return "test"} function titleForTool(t){return "Pen "+t}
    }""")
    qml("PenThicknessModel", """ListModel {
        ListElement {thickness:1;displayName:"Thin";iconPath:"thin"}
        ListElement {thickness:3;displayName:"Thick";iconPath:"thick"}
        function isValidThickness(t){return t>0 && t<=8}
        function defaultThickness(){return 1}
        function translationContext(){return "test"} function nameForThickness(t){return "Width "+t}
    }""")
    qml("PenColorModel", """ListModel { property int tool; property var colorProfile
        ListElement {toolColor:1;rgb:4289449455;displayColor:"#abcdef";displayName:"Color A";stacked:false;borderWidth:1}
        ListElement {toolColor:9;rgb:4294901760;displayColor:"#ff0000";displayName:"Red";stacked:false;borderWidth:1}
        function isValidColor(c,rgb){return c===1 || (c===9 && tool!==7)}
        function defaultColorEnum(){return 1} function defaultRgbCode(){return 4289449455}
        function displayColor(c,argb){return Qt.rgba((argb>>>16 & 255)/255,(argb>>>8 & 255)/255,(argb & 255)/255,1)}
        function displayName(c,rgb){return "Color"}
    }""")
    qml("ToolbarPositioner", "QtObject { enum Position { Left, Right, Top, Bottom } }")
    qml("ToolButton", """Item { property string iconSource; property int topInset; property int bottomInset; property bool ditherOnDisabled
        property int type; property bool multicolor; property bool selected; signal clicked(); implicitWidth:112; implicitHeight:112 }""")
    qml("ToolbarTool", "QtObject { enum Type { ToolbarButton, FoldoutButton } }")
    qml("PenTool", """Item { id: penRoot; required property Item toolbar; property int type
        property QtObject pen; property string penToolType; property string iconSource; property string label
        property Item content; property Item foldoutContent; property Item foldout: foldoutContent
        property bool foldoutVisible: !!foldout?.visible; property bool hasFoldout: !!foldoutContent
        readonly property bool sticky: true; property bool implicitlySelected; property bool selected
        property bool hasMinimumFoldoutWidth; property Item toolTip: null; property int topInset: 0; property int totalHeight: height
        implicitHeight: 112; implicitWidth: 112; signal pressed()
        onFoldoutContentChanged: if (foldoutContent) {foldoutContent.parent = penRoot; foldoutContent.visible = false}
        onContentChanged: if (content) content.parent = penRoot
    }""")
    qml("Pen", """QtObject { signal propertyChanged(); property int tool: 2; property int color: 1
        property double colorCode: 4289449455; property real thickness: 1.25; property bool snapHighlighterToText: true
        onToolChanged: propertyChanged(); onColorChanged: propertyChanged(); onColorCodeChanged: propertyChanged()
        onThicknessChanged: propertyChanged(); onSnapHighlighterToTextChanged: propertyChanged() }""")
    qml("ToolLoader", """Loader { id: loader; required property var model; property int buttonType
        required property Item toolbar; signal select(var tool); property bool shown: true
        sourceComponent: loader.model.roleName === "eraser" ? eraser
                       : loader.model.roleName === "selection" ? selection : writer
        Component { id: selection; Item { objectName: "selectionTool"; implicitWidth:112; implicitHeight:112 } }
        Component { id: writer; WritingTool {
            toolbar: loader.toolbar; type: loader.buttonType; penToolType: loader.model.roleName
            objectName: penToolType+"PenMenu"
            pen: penToolType==="secondary" ? toolbar.secondaryPen : toolbar.primaryPen
        } }
        Component { id: eraser; PenTool { id: e; toolbar:loader.toolbar; penToolType:"eraser"; pen:toolbar.eraserPen
            objectName:"eraserPenMenu"; onPressed: toolbar.requestPenSelect(e,Toolbar.SelectMode.DontActivate)
        } }
    }""")
    qml("Store", """Item { id: backend; property var store: backend; property var tools: []; property int serial:0
        readonly property int capacity: 5
        property int updates: 0
        property int visibleCount: 0
        readonly property var entries: tools.slice(0, visibleCount)
        function setVisibleCount(count) {
            if (count < 0 || count > capacity) return false
            visibleCount = count
            return true
        }
        function initializeSlots(p) {
            while (tools.length < visibleCount)
                tools = tools.concat([Object.assign({}, p, {id:"slot"+(++serial)})])
            return true
        }
        function update(id,values) {
            ++updates
            const i=entries.findIndex(x=>x.id===id);if(i<0)return false
            tools=tools.map((x,n)=>n===i?Object.assign({},x,values):x);return true
        }
        function remove(id) {
            if (!entries.some(x=>x.id===id))return false
            tools=tools.filter(x=>x.id!==id);--visibleCount;return true
        }
    }""")
    delegates = block(toolbar, r'Repeater\s*\{\s*id:\s*editingTools\b')
    delegates = delegates.replace(block(delegates, r'model:\s*ToolbarProxyModel\s*\{'), """model: ListModel {
        ListElement {roleName:"primary"} ListElement {roleName:"secondary"} ListElement {roleName:"eraser"} ListElement {roleName:"selection"} }""")
    delegates = local(delegates).replace("file:///home/root/.local/share/saved-tools/", "")
    settings = toolbar[toolbar.index("readonly property", toolbar.index("id: savedToolsBackend")):toolbar.rindex("}")]
    settings = settings.replace("ArkTokens.Style.variable.controlsHeight.large", "112")
    methods = "\n".join(block(toolbar, r"function " + name + r"\(") for name in ("closeFoldout","_select","maybeShowToolTip"))
    request = block(toolbar, r"onRequestPenSelect:")
    effective = re.search(r"readonly property\s+var savedToolsEffectivePen: (.+)", scene)[0]
    stroke_thickness = re.search(r"lineThickness:\s*(.*?)(?=\n\s*\n)",scene,re.S)[1]
    snap = re.search(r"const snapMode = (root\.savedToolsEffectivePen\.snapHighlighterToText)", scene)[1]
    props = ["property bool snapToText: " + snap]
    for k,ptype in (("lineTool","int"),("lineColor","int"),("lineArgbCode","double")):
        expr=re.search(r"^\s*"+k+r": ([^\n]+)",scene,re.M)[1]
        props.append(f"property {ptype} {k}: {expr}")
    qml("Toolbar", """import QtQml.Models
    Item { id: root; enum SelectMode { DontActivate, Activate }
        property size minSize: Qt.size(112,112)
        property var toolbar: root
        property int position: ToolbarPositioner.Position.Left; property real innerHeight: height; property real innerWidth: width
        property bool expanded: true; property Item selectedPen; property Item selectedTool
        property Item container: root; property var analytics: null; property bool isNote: true; function penToolSelectedTelemetry(){return ({})}
        property var toolbarProvider: ({colorProfile:0}); property var toolbarConfiguration: ({hideTooltips:true})
        property QtObject primaryPen: Pen{}; property QtObject secondaryPen: Pen{}; property QtObject eraserPen: Pen{tool:99}
        property real penScale: 2
        property var activePen: selectedPen?.penToolType==="secondary"?secondaryPen:selectedPen?.penToolType==="eraser"?eraserPen:primaryPen
        property var documentViewTools: root
        function calculateEraserThickness(v){return v*v}
        QtObject {id: line; property int eraser: 99}
        signal selectPen(string penType); signal requestPenSelect(var penTool,int mode)
        signal primaryPenOnboardingCompleted(); signal secondaryPenOnboardingCompleted(); signal penUnavailable()
        signal penToolSelected(int tool); onPenToolSelected: tool=>activePen.tool=tool
        signal penThicknessSelected(int thickness); onPenThicknessSelected: thickness=>activePen.thickness=thickness
        signal penColorSelected(var argb,int color); onPenColorSelected: (argb,color)=>{activePen.colorCode=argb;activePen.color=color}
        signal highlighterSnapToTextSelected(bool enabled); onHighlighterSnapToTextSelected: enabled=>activePen.snapHighlighterToText=enabled
        signal showNotification(var notification)
        function selectLastTool(){_select(selectedPen,Toolbar.SelectMode.DontActivate)}
        LoggingCategory { id: log; name:"savedtools.test"; defaultLogLevel:LoggingCategory.Warning }
        Loader {id:savedToolsBackend;source:"Store.qml"}
    """ + settings + "\n" + effective + "\n" + "\n".join(props) + "\nproperty real lineThickness: " +
        stroke_thickness.replace("Line.Eraser", "line.eraser") + "\n" + request + "\n" + methods +
        "\nGridLayout { id:toolLayout; anchors.top:parent.top; anchors.left:parent.left; rowSpacing:0;columnSpacing:0;"
        "flow:root.position===ToolbarPositioner.Position.Left || root.position===ToolbarPositioner.Position.Right?GridLayout.TopToBottom:GridLayout.LeftToRight; "
        "rows:flow===GridLayout.LeftToRight?1:-1;columns:flow===GridLayout.TopToBottom?1:-1;"+
        delegates+"\n}\n}")
    qml("WindowTest","""import QtQuick.Window
    Window { width: 1404; height: 1872; visible: true
        Toolbar { objectName:"toolbar"; width:112; height:1872 }
    }""")

def run(work):
    app = QGuiApplication.instance() or QGuiApplication([])
    engine = QQmlEngine()
    warnings = []
    engine.warnings.connect(lambda errors: warnings.extend(e.toString() for e in errors))
    component = QQmlComponent(engine, QUrl.fromLocalFile(str(work/"WindowTest.qml")))
    window=component.create()
    if not window: raise RuntimeError(component.errorString())
    def wait(condition):
        until=time.monotonic()+2
        while not condition() and time.monotonic()<until: QTest.qWait(10)
        assert condition(), "Qt scene did not reach the expected state"
    def item(name): return window.findChild(QQuickItem,name)
    bar=item("toolbar")
    # Delegate objects are visual children of a Repeater; their QObject parents can be internal contexts.
    def visual(parent,name):
        if parent.objectName()==name: return parent
        for c in parent.childItems():
            hit=visual(c,name)
            if hit is not None: return hit
        return None
    def control(name): return visual(window.contentItem(),name)
    def slot(i): return control("savedWritingTool"+str(i))
    def owner(name): return control(name+"PenMenu")
    def descendants(parent):
        yield parent
        for child in parent.childItems():
            yield from descendants(child)

    def visible_child(parent, name=None, **roles):
        for child in descendants(parent):
            if child.isVisible() and (name is None or child.objectName() == name):
                if all(child.property(key) == value for key, value in roles.items()):
                    return child
        raise AssertionError(f"Missing visible pen control {name} {roles}")

    def slots():
        return [c for c in descendants(bar) if c.objectName().startswith("savedWritingTool") and c.property("pen")]

    def entries():
        value = bar.property("savedToolsEntries")
        return value.toVariant() if hasattr(value, "toVariant") else value

    def coord(tool, vertical):
        pt = tool.mapToScene(tool.boundingRect().topLeft())
        return round(pt.y() if vertical else pt.x())

    def check_faces(faces, vertical, length, min_extent):
        """Check actual visual hit rectangles in toolbar order, including adjacent stock tools."""
        end = 0
        for face in faces:
            start = coord(face, vertical)
            extent = face.height() if vertical else face.width()
            assert face.isVisible() and extent >= min_extent, (face.objectName(), extent)
            assert start >= end - 1, (face.objectName(), start, end)
            end = start + extent
        assert end <= length + 1, (length, end)

    def wait_for_count(count):
        wait(lambda: len(entries()) == count and len(slots()) == count)
        assert not any(c.isVisible() for c in descendants(bar) if c.objectName() == "addWritingTool")

    def select_and_edit(slot):
        if bar.property("selectedPen") != slot:
            slot.pressed.emit()
        if not slot.property("foldoutVisible"):
            slot.pressed.emit()
        wait(lambda: slot.property("foldoutVisible"))

    def press(owner, **roles):
        visible_child(owner.property("foldout"), **roles).pressed.emit()

    wait(lambda: owner("primary") and owner("secondary"))
    primary, secondary, eraser = [owner(key) for key in ("primary", "secondary", "eraser")]
    main_pen = primary.property("pen")
    primary.pressed.emit()
    # Both stock faces stay editable normally and their settings stay intact when extra pens change.
    press(primary, tool=3)
    assert main_pen.property("tool") == 3
    store = bar.property("savedToolsStore")
    store.setVisibleCount(3)
    wait_for_count(3)
    saved = slots()
    store.setVisibleCount(5)
    wait_for_count(5)
    saved.extend([slot(4), slot(5)])
    second, fifth = saved[1], saved[4]
    selection = control("selectionTool")
    assert [slot(i + 1) for i in range(5)] == saved and len(slots()) == 5
    start = entries()
    ids = [row["id"] for row in start]
    assert len(set(ids)) == 5
    assert all({k:v for k,v in row.items() if k != "id"} == {k:v for k,v in start[0].items() if k != "id"}
               for row in start)
    # The top dock can reserve a 112-pixel close cell out of the 1404-pixel edge.
    for orientation, length in ((0, 1872), (1, 1872), (2, 1404), (2, 1292), (3, 1404)):
        vertical = orientation in (0, 1)
        bar.setProperty("position", orientation)
        bar.setWidth(112 if vertical else length)
        bar.setHeight(length if vertical else 112)
        QTest.qWait(50)
        faces = [primary, secondary, *saved, eraser, selection]
        check_faces(faces, vertical, length, 112 if vertical else 89)
        select_and_edit(second)
        press(second, tool=2)
        press(second, thickness=3)
        press(second, toolColor=9)
        assert entries()[1]["colorCode"] == 4294901760
        updates = store.property("updates")
        second.change({"color": 9, "colorCode": -65536})
        assert store.property("updates") == updates
        assert (bar.property("lineTool"), bar.property("lineColor"), bar.property("lineArgbCode"),
                bar.property("lineThickness")) == (2, 9, 4294901760, 1.5)
        assert bar.property("selectedPen") == second and second.property("foldoutVisible")
        # Native ensureSelection fixes an incompatible color when moving to a highlighter.
        press(second, tool=7)
        wait(lambda: entries()[1]["color"] == 1 and entries()[1]["colorCode"] == 4289449455)
        toggle = visible_child(second.property("foldout"), label="Snap to text")
        before = entries()[1]["snapHighlighterToText"]
        toggle.clicked.emit()
        assert entries()[1]["snapHighlighterToText"] != before
        assert bar.property("snapToText") == (not before)
        assert [row["id"] for row in entries()] == ids
        assert entries()[:1] + entries()[2:] == start[:1] + start[2:]

    select_and_edit(fifth)
    press(fifth, thickness=3)
    assert entries()[4]["id"] == ids[4] and entries()[4]["thickness"] == 3
    assert entries()[3] == start[3]
    assert main_pen.property("tool") == 3 and main_pen.property("color") == 1
    assert main_pen.property("thickness") == 1.25 and secondary.property("pen").property("tool") == 2
    bar.selectPen.emit("primary")
    assert bar.property("selectedPen") == primary and bar.property("lineTool") == 3
    assert not any(c.isVisible() for c in descendants(primary) if c.objectName() == "removeSavedWritingTool")
    eraser.pressed.emit()
    assert bar.property("lineTool") == 99 and bar.property("lineThickness") == 1.25**2 / 2
    second.pressed.emit()
    assert bar.property("lineTool") == 7
    select_and_edit(second)
    visible_child(second.property("foldout"), "removeSavedWritingTool").clicked.emit()
    wait(lambda: len(slots()) == 4 and len(entries()) == 4)
    assert [row["id"] for row in entries()] == ids[:1] + ids[2:]
    assert bar.property("selectedPen") == primary
    # When the firmware groups secondary under More tools, all four remaining
    # slots must move next to primary and leave the eraser reachable.
    bar.setWidth(1008)
    secondary_loader = control("editingToolLoader_secondaryPenMenu")
    secondary_loader.setProperty("shown", False)
    wait(lambda: bar.property("savedToolsAnchor") == "primaryPenMenu" and len(slots()) == 4)
    QTest.qWait(50)
    short_slots = [slot(i) for i in range(1, 5)]
    assert coord(short_slots[0], False) == 112
    assert [face.property("savedToolsSlotId") for face in short_slots] == ids[:1] + ids[2:]
    check_faces([primary, *short_slots, eraser, selection], False, 1008, 89)
    # Paste/selection can temporarily leave a stock pen pointing at a non-writing tool.
    # New slots use the next valid pen, or the firmware default if both are unavailable.
    secondary.property("pen").setProperty("tool", 7)
    store.setVisibleCount(5)
    main_pen.setProperty("tool", 99)
    wait_for_count(5)
    replacement = slot(5)
    select_and_edit(replacement)
    assert replacement.property("savedToolsSlotId") not in ids
    assert entries()[-1]["tool"] == 7
    visible_child(replacement.property("foldout"), "removeSavedWritingTool").clicked.emit()
    wait(lambda: len(entries()) == 4)
    primary.property("pen").setProperty("tool", 99)
    secondary.property("pen").setProperty("tool", 99)
    primary.property("pen").setProperty("thickness", -2)
    store.setVisibleCount(5)
    wait_for_count(5)
    select_and_edit(slot(5))
    wait(lambda: entries()[-1]["tool"] == 2 and entries()[-1]["thickness"] == 1)
    bar.setProperty("expanded", False)
    QTest.qWait(10)
    assert all(not c.isVisible() for c in [primary, secondary, eraser, *slots()])
    assert not warnings, warnings
    window.close()
    print("Passed five-slot add/edit/remove, slot identity, stock switching, and toolbar geometry on all four edges.")

if __name__=="__main__":
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument("applied",type=Path,help="Fresh output of verify-patch.py")
    args=parser.parse_args()
    with tempfile.TemporaryDirectory() as tmp:
        work=Path(tmp)
        fixtures(work,args.applied)
        run(work)
