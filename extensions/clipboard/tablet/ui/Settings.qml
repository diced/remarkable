import QtQuick
import QtQuick.Layouts
import QtQuick.Controls.Basic as C
import "native" 1.0 as Native

C.Popup {
    id: panel
    readonly property var link: Native.Link
    property bool confirmForget: false
    property bool sawPairing: false
    property string feedback: ""

    width: parent ? Math.min(parent.width - 64, 792) : 792
    height: Math.min(body.implicitHeight + topPadding + bottomPadding, parent ? parent.height - 64 : 900)
    x: parent ? (parent.width - width) / 2 : 0
    y: parent ? (parent.height - height) / 2 : 0
    padding: 36
    modal: true
    focus: true
    font.pixelSize: 28
    palette.windowText: "black"
    C.Overlay.modal: Rectangle { color: "#28000000" }
    background: Rectangle { color: "white"; border.color: "black"; border.width: 2; radius: 12 }

    // Also cancel an open request still queued on the socket.
    onAboutToHide: if (link.connected && !link.paired) link.cancelPairing()
    onClosed: destroy()

    function showFeedback(message) {
        feedback = message
        feedbackTimer.restart()
    }
    Timer { id: feedbackTimer; interval: 5000; onTriggered: panel.feedback = "" }

    Connections {
        target: panel.link
        function onPanelFeedback(message) { panel.showFeedback(message) }
        function onStateChanged() {
            if (!panel.link.paired) {
                panel.confirmForget = false
                panel.feedback = ""
            }
            if (!panel.link.connected) {
                panel.sawPairing = false
            } else if (panel.link.pairingOpen) {
                panel.sawPairing = true
            } else if (panel.sawPairing) {
                panel.sawPairing = false
                panel.showFeedback(panel.link.paired ? qsTr("PC paired") : qsTr("Pairing closed. You can start again."))
            }
        }
    }

    component PanelButton: C.Button {
        id: action
        property bool primary: false
        readonly property bool filled: enabled && (primary !== down)
        leftPadding: flat ? 12 : 24
        rightPadding: leftPadding
        implicitHeight: 76
        font.pixelSize: 28
        contentItem: Text {
            text: action.text
            font: action.font
            color: !action.enabled ? "#777" : action.filled ? "white" : "black"
            horizontalAlignment: Text.AlignHCenter
            verticalAlignment: Text.AlignVCenter
        }
        background: Rectangle {
            color: action.filled ? "black" : "white"
            radius: 8
            border.width: action.visualFocus ? 4 : action.flat ? 0 : 2
            border.color: action.enabled ? "black" : "#777"
        }
    }

    component Setting: C.Switch {
        id: setting
        required property bool current
        signal request(bool value)
        Layout.fillWidth: true
        implicitHeight: 82
        padding: 0
        checked: current
        onToggled: {
            const value = checked
            // A failed write must not leave the switch displaying unconfirmed consent.
            checked = Qt.binding(() => setting.current)
            request(value)
        }
        contentItem: Text {
            text: setting.text
            font: setting.font
            color: "black"
            rightPadding: setting.indicator.width + 20
            verticalAlignment: Text.AlignVCenter
        }
        indicator: Rectangle {
            implicitWidth: 82
            implicitHeight: 46
            x: setting.width - width
            y: (setting.height - height) / 2
            radius: height / 2
            color: setting.checked ? "black" : "white"
            border.color: "black"
            border.width: setting.visualFocus ? 4 : 2
            Rectangle {
                width: 32
                height: width
                radius: width / 2
                x: 7 + setting.visualPosition * (parent.width - width - 14)
                anchors.verticalCenter: parent.verticalCenter
                color: setting.checked ? "white" : "black"
            }
        }
    }

    contentItem: Flickable {
        id: viewport
        contentWidth: width
        contentHeight: body.implicitHeight
        interactive: contentHeight > height
        boundsBehavior: Flickable.StopAtBounds
        clip: true
        C.ScrollIndicator.vertical: C.ScrollIndicator {}

        ColumnLayout {
            id: body
            width: viewport.width
            spacing: 22

            RowLayout {
                Layout.fillWidth: true
                C.Label {
                    Layout.fillWidth: true
                    font.bold: true
                    font.pixelSize: 40
                    text: panel.confirmForget ? qsTr("Forget this PC?") :
                          panel.link.pairingOpen ? qsTr("Pair PC") : qsTr("PC sync")
                }
                PanelButton {
                    flat: true
                    visible: !panel.confirmForget
                    text: panel.link.pairingOpen ? qsTr("Cancel") : qsTr("Close")
                    onClicked: {
                        if (panel.link.pairingOpen) panel.link.cancelPairing()
                        else panel.close()
                    }
                }
            }
            Rectangle { Layout.fillWidth: true; implicitHeight: 2; color: "#b0b0b0" }

            ColumnLayout {
                visible: panel.link.pairingOpen
                Layout.fillWidth: true
                spacing: 22
                C.Label {
                    Layout.fillWidth: true
                    wrapMode: Text.WordWrap
                    text: !panel.link.pairingCode.length ?
                          qsTr("On your PC, choose “Pair reMarkable…” in the clipboard app. Enter the tablet’s address within two minutes.") :
                          panel.link.pairingApproved ? qsTr("Waiting for confirmation on your PC.") :
                          qsTr("Compare this code with the one on your PC.")
                }
                C.Label {
                    visible: !panel.link.pairingCode.length
                    Layout.fillWidth: true
                    wrapMode: Text.Wrap
                    textFormat: Text.PlainText
                    font.pixelSize: 26
                    text: panel.link.pairingAddress.length ? panel.link.pairingAddress.split(" · ").join("\n") :
                          qsTr("If no address appears, connect to Wi-Fi and reopen pairing.")
                }
                C.Label {
                    Layout.alignment: Qt.AlignHCenter
                    visible: panel.link.pairingCode.length === 8
                    text: panel.link.pairingCode.slice(0, 4) + "  " + panel.link.pairingCode.slice(4)
                    font.bold: true
                    font.pixelSize: 60
                    font.letterSpacing: 2
                }
                PanelButton {
                    Layout.alignment: Qt.AlignHCenter
                    primary: true
                    visible: panel.link.pairingCode.length === 8 && !panel.link.pairingApproved
                    text: qsTr("Codes match")
                    onClicked: if (!panel.link.approvePairing(panel.link.pairingCode))
                        panel.showFeedback(qsTr("Couldn’t confirm pairing."))
                }
            }

            ColumnLayout {
                visible: panel.confirmForget
                Layout.fillWidth: true
                spacing: 22
                C.Label {
                    Layout.fillWidth: true
                    wrapMode: Text.WordWrap
                    text: qsTr("Clipboard sharing will stop. You’ll need to pair both devices again.")
                }
                RowLayout {
                    Layout.fillWidth: true
                    PanelButton { text: qsTr("Keep PC"); onClicked: panel.confirmForget = false }
                    Item { Layout.fillWidth: true }
                    PanelButton {
                        primary: true
                        text: qsTr("Forget PC")
                        onClicked: {
                            panel.confirmForget = false
                            if (!panel.link.forgetPeer()) panel.showFeedback(qsTr("Couldn’t forget this PC."))
                        }
                    }
                }
            }

            ColumnLayout {
                visible: !panel.link.pairingOpen && !panel.confirmForget
                Layout.fillWidth: true
                spacing: 10
                RowLayout {
                    Layout.fillWidth: true
                    C.Label {
                        Layout.fillWidth: true
                        font.bold: true
                        wrapMode: Text.WordWrap
                        text: {
                            if (!panel.link.connected) return qsTr("Clipboard service offline")
                            if (!panel.link.paired) return qsTr("No paired PC")
                            const connection = panel.link.macOnline ? qsTr("PC connected") : qsTr("Waiting for PC")
                            return panel.link.paused ? qsTr("%1 · Sharing paused").arg(connection) : connection
                        }
                    }
                    PanelButton {
                        visible: !panel.link.paired
                        enabled: panel.link.connected
                        primary: true
                        text: qsTr("Pair PC")
                        onClicked: if (!panel.link.openPairing()) panel.showFeedback(qsTr("Couldn’t open pairing."))
                    }
                }
                Setting {
                    visible: panel.link.paired
                    text: qsTr("Automatic sync")
                    current: panel.link.automatic
                    onRequest: value => {
                        panel.feedback = ""
                        if (!panel.link.setAutomatic(value)) panel.showFeedback(qsTr("Couldn’t change automatic sync."))
                    }
                }
                Setting {
                    visible: panel.link.paired
                    text: qsTr("Pause sharing")
                    current: panel.link.paused
                    onRequest: value => {
                        panel.feedback = ""
                        if (!panel.link.setPaused(value)) panel.showFeedback(qsTr("Couldn’t change sharing."))
                    }
                }
                RowLayout {
                    visible: panel.link.paired
                    Layout.fillWidth: true
                    Layout.topMargin: 12
                    PanelButton {
                        flat: true
                        text: qsTr("Forget PC…")
                        onClicked: { panel.feedback = ""; panel.confirmForget = true }
                    }
                    Item { Layout.fillWidth: true }
                    PanelButton {
                        primary: true
                        text: qsTr("Send clipboard to PC")
                        enabled: panel.link.macOnline && !panel.link.paused && !panel.link.pendingPanelSend
                        onClicked: {
                            panel.feedback = ""
                            if (!panel.link.sendCurrent(true)) panel.showFeedback(qsTr("No shareable clipboard item."))
                        }
                    }
                }
            }

            C.Label {
                visible: text.length > 0 && !panel.confirmForget
                Layout.fillWidth: true
                font.pixelSize: 25
                wrapMode: Text.WordWrap
                text: {
                    if (panel.feedback) return panel.feedback
                    if (!panel.link.paired) return ""
                    if (panel.link.pendingPanelSend) return qsTr("Waiting for PC confirmation…")
                    const seconds = panel.link.ttl
                    if (seconds === 3600) return qsTr("Shared items expire after 1 hour.")
                    if (seconds % 60 === 0) return qsTr("Shared items expire after %1 min.").arg(seconds / 60)
                    return qsTr("Shared items expire after %1 sec.").arg(seconds)
                }
            }
        }
    }
}
