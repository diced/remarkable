import QtQuick
import xofm.libs.toolbar

WritingTool {
    id: slot
    required property int slotIndex
    objectName: "savedWritingTool" + (slotIndex + 1)
    readonly property var savedToolsPreset: toolbar.savedToolsEntries[slotIndex] ?? null
    readonly property string savedToolsSlotId: savedToolsPreset?.id ?? ""
    savedToolsEditor: slot
    penToolType: "primary"
    label: qsTr("Tool %1").arg(slotIndex + 3)
    toolTip: null

    pen: QtObject {
        readonly property int tool: slot.savedToolsPreset?.tool ?? 0
        readonly property int color: slot.savedToolsPreset?.color ?? 0
        readonly property double colorCode: slot.savedToolsPreset?.colorCode ?? 0
        readonly property real thickness: slot.savedToolsPreset?.thickness ?? 0
        readonly property bool snapHighlighterToText: slot.savedToolsPreset?.snapHighlighterToText ?? false
    }

    Connections {
        target: slot.toolbar
        function onSelectPen(penType) {
            if (penType === "auto" && slot.toolbar.selectedPen === slot)
                slot.toolbar.requestPenSelect(slot, Toolbar.SelectMode.DontActivate)
        }
    }

    function change(fields) {
        const entry = savedToolsPreset
        if (!entry || Object.keys(fields).every(key => {
            const value = fields[key]
            // The picker emits signed QRgb, while the store returns unsigned QRgb.
            return entry[key] === value || (key === "colorCode" && value < 0 &&
                    value === (value | 0) && entry[key] === (value >>> 0))
        })) return
        const editedId = entry.id
        if (!toolbar.savedToolsStore.update(editedId, fields)) {
            toolbar.showNotification({message: qsTr("Couldn’t update tool")})
            return
        }
        // A different pen type can have a different palette. Let the native models
        // rebind before applying the same defaults as the two built-in pens.
        if (fields.tool !== undefined) {
            Qt.callLater(function() {
                if (slot.savedToolsSlotId === editedId) slot.ensureSelection()
            })
        }
    }

    function removeSlot() {
        const idToRemove = savedToolsSlotId
        const bar = toolbar
        if (!idToRemove) return
        const wasSelected = bar.selectedPen === slot
        const removed = bar.savedToolsStore.remove(idToRemove)
        if (!removed)
            bar.showNotification({message: qsTr("Couldn’t remove tool")})
        if (wasSelected && (removed || !bar.savedToolsEntries.some(pen => pen.id === idToRemove))) {
            bar.selectPen("primary")
            bar.closeFoldout()
        }
    }
}
