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

    width: parent ? Math.min(parent.width - 48, 680) : 680
    height: Math.min(body.implicitHeight + topPadding + bottomPadding, parent ? parent.height - 48 : 900)
    x: parent ? (parent.width - width) / 2 : 0
    y: parent ? (parent.height - height) / 2 : 0
    padding: 28
    modal: true
    focus: true
    font.pixelSize: 28
    background: Rectangle { color: "white"; border.color: "black"; border.width: 2; radius: 8 }

    // Also cancel an open request still queued on the socket.
    onAboutToHide: if (link.connected && !link.paired) link.cancelPairing()
    onClosed: destroy()

    Connections {
        target: panel.link
        function onStateChanged() {
            if (!panel.link.connected) {
                panel.sawPairing = false
                panel.confirmForget = false
                panel.feedback = ""
                return
            }
            if (panel.link.pairingOpen) {
                panel.sawPairing = true
                panel.feedback = ""
            } else if (panel.sawPairing) {
                panel.sawPairing = false
                panel.feedback = panel.link.paired ? qsTr("PC paired") : qsTr("Pairing closed. You can start again.")
            }
            if (!panel.link.paired) panel.confirmForget = false
        }
    }

    contentItem: Flickable {
        id: viewport
        contentWidth: width
        contentHeight: body.implicitHeight
        interactive: contentHeight > height
        boundsBehavior: Flickable.StopAtBounds
        clip: true

        ColumnLayout {
            id: body
            width: viewport.width
            spacing: 16

            C.Label {
                font.bold: true
                text: panel.confirmForget ? qsTr("Forget this PC?") :
                      panel.link.pairingOpen ? qsTr("Pair PC") : qsTr("PC sync")
            }

            ColumnLayout {
                visible: panel.link.pairingOpen
                Layout.fillWidth: true
                spacing: 14
                C.Label {
                    Layout.fillWidth: true
                    wrapMode: Text.WordWrap
                    text: panel.link.pairingCode.length === 0 ?
                          qsTr("On your PC, choose “Pair reMarkable…” in the clipboard app. Enter the tablet’s LAN or Tailscale address within two minutes.") :
                          panel.link.pairingApproved ? qsTr("Waiting for confirmation on your PC.") :
                          qsTr("Compare this code with the one on your PC.")
                }
                C.Label {
                    visible: panel.link.pairingCode.length === 0 && text.length > 0
                    Layout.fillWidth: true
                    wrapMode: Text.WrapAnywhere
                    font.pixelSize: 25
                    text: panel.link.pairingAddress.split(" · ").join("\n")
                }
                C.Label {
                    visible: panel.link.pairingCode.length === 8
                    text: panel.link.pairingCode.slice(0, 4) + " " + panel.link.pairingCode.slice(4)
                    font.bold: true
                    font.pixelSize: 52
                    font.letterSpacing: 2
                }
                RowLayout {
                    C.Button {
                        text: qsTr("Cancel")
                        onClicked: panel.link.cancelPairing()
                    }
                    C.Button {
                        visible: panel.link.pairingCode.length === 8 && !panel.link.pairingApproved
                        text: qsTr("Codes match")
                        onClicked: if (!panel.link.approvePairing(panel.link.pairingCode))
                            panel.feedback = qsTr("Couldn’t confirm pairing.")
                    }
                }
            }

            ColumnLayout {
                visible: panel.confirmForget
                Layout.fillWidth: true
                C.Label {
                    Layout.fillWidth: true
                    wrapMode: Text.WordWrap
                    text: qsTr("Clipboard sharing will stop. You’ll need to pair both devices again.")
                }
                RowLayout {
                    C.Button { text: qsTr("Keep PC"); onClicked: panel.confirmForget = false }
                    C.Button {
                        text: qsTr("Forget PC")
                        onClicked: {
                            panel.confirmForget = false
                            if (!panel.link.forgetPeer()) panel.feedback = qsTr("Couldn’t forget this PC.")
                        }
                    }
                }
            }

            ColumnLayout {
                visible: !panel.link.pairingOpen && !panel.confirmForget
                Layout.fillWidth: true
                spacing: 16
                C.Label {
                    text: !panel.link.connected ? qsTr("Service offline") : !panel.link.paired ? qsTr("No paired PC") :
                          panel.link.macOnline ? qsTr("PC connected") : qsTr("Waiting for PC")
                }
                C.Button {
                    visible: !panel.link.paired
                    enabled: panel.link.connected
                    text: qsTr("Pair PC")
                    onClicked: {
                        panel.feedback = panel.link.openPairing() ? "" : qsTr("Couldn’t open pairing.")
                    }
                }
                C.CheckBox {
                    visible: panel.link.paired
                    text: qsTr("Automatic sync")
                    checked: panel.link.automatic
                    onClicked: panel.link.setPolicy(checked, panel.link.paused, panel.link.ttl)
                }
                C.CheckBox {
                    visible: panel.link.paired
                    text: qsTr("Pause sharing")
                    checked: panel.link.paused
                    onClicked: panel.link.setPolicy(panel.link.automatic, checked, panel.link.ttl)
                }
                C.Label {
                    visible: panel.link.paired
                    text: qsTr("Clipboard expires after %1 seconds").arg(panel.link.ttl)
                }
                C.Button {
                    visible: panel.link.paired
                    text: qsTr("Send clipboard to PC")
                    enabled: panel.link.macOnline && !panel.link.paused
                    onClicked: panel.feedback = panel.link.sendCurrent(true) ? qsTr("Sent") : qsTr("No shareable item")
                }
                RowLayout {
                    C.Button { text: qsTr("Close"); onClicked: panel.close() }
                    C.Button {
                        visible: panel.link.paired
                        text: qsTr("Forget…")
                        onClicked: { panel.feedback = ""; panel.confirmForget = true }
                    }
                }
            }
            C.Label {
                visible: text.length > 0
                Layout.fillWidth: true
                wrapMode: Text.WordWrap
                text: panel.feedback
            }
        }
    }
}
