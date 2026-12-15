import QtQuick
import QtQuick.Controls.Basic as C
import "native" 1.0 as Native

Item {
    id: host
    property var notebook
    property int textCopyType: -1
    property var navigator
    property var layoutModel
    property var notifications
    property var activeDocument
    readonly property real noticeInset: activeDocument?.rmucNotificationInset ?? 0
    readonly property string quickSettings: "settings/window/quicksettings"
    property bool screenshotPending: false
    property int closeChecks: 0
    property int framesNeeded: 0
    readonly property string pendingCopy: link.pendingCopyID
    property string localNotice: ""
    Component.onCompleted: link.attachHost()
    onPendingCopyChanged: {
        progressDelay.stop()
        progress.stop()
        if (pendingCopy) {
            toastTimer.stop()
            if (link.macOnline) progressDelay.start()
        }
    }
    function feedback(message) {
        if (activeDocument && activeDocument.visible && !noticeInset) {
            activeDocument.showNotification({message: message}, 5000)
        } else if (!noticeInset && notifications) {
            notifications.enqueue({text: message, timeout: 5000})
        } else {
            localNotice = message
            toastTimer.restart()
        }
    }
    Loader {
        id: camera
        active: false
        source: "ScreenCapture.qml"
        onLoaded: take()
        onStatusChanged: if (status === Loader.Error)
            host.feedback(qsTr("Screenshot capture unavailable"))
        function take() {
            if (!host.layoutModel.contains(host.quickSettings)) item.capture()
        }
    }
    function requestScreenshot() {
        if (screenshotPending) return
        if (!navigator || !layoutModel) {
            feedback(qsTr("Screenshot capture unavailable"))
            return
        }
        toastTimer.stop()
        progressDelay.stop()
        progress.stop()
        screenshotPending = true
        closeChecks = 0
        // Let the originating Quick Settings button finish dispatching its click.
        Qt.callLater(host.closeForScreenshot)
    }
    function closeForScreenshot() {
        if (layoutModel.contains(quickSettings)) navigator.close(quickSettings)
        if (layoutModel.contains(quickSettings)) closing.start()
        else awaitRepaint()
    }
    function requestFrame() {
        const window = host.Window.window
        if (framesNeeded && window && typeof window.update === "function") window.update()
    }
    function awaitRepaint() {
        closing.stop()
        // A frame already in flight may still contain the panel. Request a
        // second presentation after that frame, then capture the settled surface.
        framesNeeded = 2
        repaintFallback.start()
        requestFrame()
    }
    function takeAfterRepaint() {
        if (!screenshotPending) return
        framesNeeded = 0
        repaintFallback.stop()
        screenshotPending = false
        if (layoutModel.contains(quickSettings)) {
            feedback(qsTr("Close Quick Settings to take a screenshot"))
            return
        }
        if (camera.status === Loader.Error) camera.active = false
        if (!camera.active) camera.active = true
        else if (camera.status === Loader.Ready) camera.take()
    }
    Timer {
        id: closing
        interval: 32
        repeat: true
        onTriggered: {
            if (!host.layoutModel.contains(host.quickSettings)) host.awaitRepaint()
            else if (++host.closeChecks >= 75) {
                stop()
                host.screenshotPending = false
                host.feedback(qsTr("Close Quick Settings to take a screenshot"))
            }
        }
    }
    Connections {
        target: host.framesNeeded ? host.Window.window : null
        function onFrameSwapped() {
            if (!host.framesNeeded) return
            if (--host.framesNeeded) Qt.callLater(host.requestFrame)
            else Qt.callLater(host.takeAfterRepaint)
        }
    }
    // Some display backends do not report frame presentations.
    Timer { id: repaintFallback; interval: 600; onTriggered: host.takeAfterRepaint() }
    readonly property var link: Native.Link
    Connections {
        target: host.link
        function onNotice(message) {
            host.feedback(message)
        }
        function onScreenshotRequested() { host.requestScreenshot() }
        function onWriteNotebookText(value) {
            if (host.notebook) host.notebook.setTextFromString(value)
        }
        function onClearNotebookText(value) {
            if (host.notebook && host.notebook.lastCopiedType === host.textCopyType && host.notebook.hasText && host.notebook.textString() === value)
                host.notebook.setTextFromString("")
        }
    }
    Connections {
        target: host.notebook || null
        function onTextChanged() {
            if (host.link.automatic && host.notebook.hasText)
                host.link.observeNotebookText(host.notebook.textString())
        }
    }
    // Keep short transfers quiet. A transient overlay can disappear on ACK
    // without replacing a notebook's native Paste or Capture action.
    Timer {
        id: progressDelay
        interval: 650
        onTriggered: if (host.pendingCopy && host.link.macOnline) progress.start()
    }
    Timer { id: progress; interval: 9000 }
    Timer { id: toastTimer; interval: 5000 }
    Rectangle {
        parent: host.C.Overlay.overlay || host.Window.window?.contentItem || host
        z: 11000
        visible: !host.screenshotPending && (toastTimer.running ||
                 (progress.running && !!host.pendingCopy && host.link.macOnline))
        anchors.horizontalCenter: parent.horizontalCenter
        anchors.bottom: parent.bottom
        anchors.bottomMargin: 48 + host.noticeInset
        width: Math.min(parent.width - 48, toastLabel.implicitWidth + 48)
        height: toastLabel.implicitHeight + 26
        color: "white"
        border.width: 2
        border.color: "black"
        radius: 8
        Text {
            id: toastLabel
            anchors.centerIn: parent
            width: parent.width - 48
            horizontalAlignment: Text.AlignHCenter
            wrapMode: Text.WordWrap
            font.pixelSize: 29
            color: "black"
            text: toastTimer.running ? host.localNotice :
                  host.link.pendingScreenshot ? qsTr("Sending screenshot to PC…") : qsTr("Sending to PC…")
        }
    }
    // Basic TextField and TextArea expose paste() even on a tablet without a keyboard.
    C.Button {
        id: fieldPaste
        parent: host.C.Overlay.overlay || host.Window.window?.contentItem || host
        readonly property var field: host.Window.window?.activeFocusItem
        visible: !!field && field.visible && field.enabled && typeof field.paste === "function" && !field.readOnly &&
                 !(field.inputMethodHints & (Qt.ImhHiddenText | Qt.ImhSensitiveData)) &&
                 (host.link.kind === "url" || host.link.kind === "text")
        z: 10000
        anchors.right: parent.right
        anchors.top: parent.top
        anchors.margins: 12
        implicitHeight: 68
        horizontalPadding: 22
        focusPolicy: Qt.NoFocus
        font.pixelSize: 26
        text: qsTr("Paste from PC")
        onClicked: if (visible && host.link.safeFocus()) field.paste()
    }
}
