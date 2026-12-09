import QtQuick
import QtQuick.Layouts
import QtQuick.Controls.Basic as C
import ark.controls as Ark
import ark.tokens as Tokens
import "States.js" as States

C.Popup {
    id: page
    objectName: "tailscaleDetails"
    required property var link
    readonly property var info: link.status
    readonly property bool connected: info.state === "Running"
    readonly property var online: info.online || []
    readonly property var offline: info.offline || []
    readonly property var devices: offlineFilter.checked ? Array.from(online).concat(Array.from(offline)) : online
    property string expandedPeer: ""

    x: 0
    y: 0
    width: parent ? parent.width : 0
    height: parent ? parent.height : 0
    padding: 0
    modal: true
    dim: false
    focus: true
    closePolicy: C.Popup.CloseOnEscape
    background: Rectangle { color: "white" }

    contentItem: Item {
        Ark.NavigationBar {
            id: navigation
            width: parent.width
            type: Tokens.NavigationBar.secondary

            Ark.NavigationBar.Button {
                objectName: "tailscaleBack"
                text: qsTr("Back")
                textPosition: Ark.Button.TextPosition.Right
                iconSource: "qrc:/ark/icons/chevron_left"
                onClicked: page.close()
            }
            Item { Layout.fillWidth: true }
            Ark.NavigationBar.Button {
                text: qsTr("Refresh")
                enabled: !page.link.changing
                onClicked: page.link.refresh()
            }
        }

        ColumnLayout {
            anchors {
                top: navigation.bottom
                left: parent.left
                right: parent.right
                bottom: parent.bottom
                leftMargin: Ark.Values.settings.horizontalMargin.secondLevel
                rightMargin: Ark.Values.settings.horizontalMargin.secondLevel
                topMargin: Ark.Values.spacing.large
                bottomMargin: Ark.Values.margin.vertical.large
            }
            spacing: Ark.Values.spacing.large

            Ark.Title { type: Ark.Title.Large; text: qsTr("Tailscale"); Layout.fillWidth: true }

            Ark.Panel {
                Layout.fillWidth: true
                label: page.link.changing ? qsTr("Updating…") : States.title(page.info.state)
                iconSource: "qrc:/ark/icons/link"
                action: Ark.Toggle {
                    id: connectionSwitch
                    objectName: "tailscaleSwitch"
                    visible: !!page.info.canStart || !!page.info.canStop
                    enabled: visible && !page.link.changing
                    checked: !!page.info.canStop
                    text: qsTr("Tailscale connection")
                    onToggled: {
                        const wanted = checked
                        checked = Qt.binding(() => !!page.info.canStop)
                        page.link.setConnected(wanted)
                    }
                }
                descriptionItem: Column {
                    spacing: Ark.Values.spacing.xsmall
                    Ark.Label {
                        width: parent.width; visible: !!page.info.ip
                        type: Ark.Label.SmallSubtle
                        text: [page.info.name, page.info.ip].filter(Boolean).join("  ·  ")
                        textFormat: Text.PlainText; elide: Text.ElideMiddle
                    }
                    Ark.Label {
                        width: parent.width; visible: !!page.info.network
                        type: Ark.Label.SmallSubtle
                        text: qsTr("Tailnet  %1").arg(page.info.network || "")
                        textFormat: Text.PlainText; elide: Text.ElideMiddle
                    }
                    Ark.Body {
                        width: parent.width; visible: !!text
                        type: Ark.Body.Small
                        text: page.link.actionError || States.hint(page.info.state) || page.info.health || ""
                        textFormat: Text.PlainText; wrapMode: Text.Wrap
                    }
                }
            }

            RowLayout {
                Layout.fillWidth: true
                visible: page.connected
                Ark.Title {
                    Layout.fillWidth: true
                    type: Ark.Title.Medium
                    text: !page.info.detailed ? qsTr("Devices") : offlineFilter.checked
                          ? qsTr("All devices (%1)").arg(page.devices.length)
                          : qsTr("Devices online (%1)").arg(page.online.length)
                }
                Ark.CheckBox {
                    id: offlineFilter
                    objectName: "tailscaleOffline"
                    visible: page.offline.length > 0
                    text: qsTr("Show offline (%1)").arg(page.offline.length)
                    onToggled: { page.expandedPeer = ""; peers.positionViewAtBeginning() }
                }
            }
            Ark.Body {
                Layout.fillWidth: true
                visible: page.connected && page.devices.length === 0
                text: page.info.detailed ? qsTr("No other devices online.") : qsTr("Loading devices…")
            }
            ListView {
                id: peers
                objectName: "tailscalePeers"
                Layout.fillWidth: true
                Layout.fillHeight: true
                clip: true
                reuseItems: true
                boundsBehavior: Flickable.StopAtBounds
                model: page.connected ? page.devices : []
                C.ScrollIndicator.vertical: C.ScrollIndicator {}
                delegate: Column {
                    id: device
                    required property var modelData
                    readonly property string ip: modelData.ip || ""
                    readonly property bool expanded: !!ip && page.expandedPeer === ip
                    width: ListView.view.width
                    Ark.CellItem {
                        width: parent.width
                        text: States.cellText(device.modelData.name)
                        status: States.peerState(device.modelData)
                        iconSource: !device.ip ? "" : device.expanded ? "qrc:/ark/icons/chevron_small_up" : "qrc:/ark/icons/chevron_small_down"
                        onClicked: page.expandedPeer = device.expanded ? "" : device.ip
                    }
                    Ark.Label {
                        width: parent.width
                        visible: device.expanded
                        type: Ark.Label.SmallSubtle
                        text: device.ip; textFormat: Text.PlainText
                        bottomPadding: Ark.Values.spacing.small
                    }
                    Ark.FoldoutDivider { width: parent.width }
                }
            }
        }
    }
}
