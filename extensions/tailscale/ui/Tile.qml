import QtQuick
import QtQuick.Controls.Basic as C
import xofm.libs.settings as Settings
import "native" 1.0 as Native

Settings.QuickSettingsToggle {
    id: tile
    objectName: "tailscaleToggle"
    property var page: null

    // Keep the firmware's button and state colors. Ark's icon loader only resolves bundled assets.
    iconSource: ""
    contentItem: Item {
        Item {
            id: glyph
            anchors.centerIn: parent
            width: tile.tokens.content.icon.idle.sizing
            height: width
            readonly property color ink: tile.tokens.content.icon[tile.state].fill
            Repeater {
                model: 9
                Rectangle {
                    required property int index
                    readonly property bool solid: index === 1 || (index >= 3 && index <= 5)
                    width: glyph.width * 5.6 / 24
                    height: width
                    radius: width / 2
                    x: (5 + 7 * (index % 3)) * glyph.width / 24 - radius
                    y: (5 + 7 * Math.floor(index / 3)) * glyph.height / 24 - radius
                    color: solid ? glyph.ink : "transparent"
                    border.color: glyph.ink
                    border.width: solid ? 0 : Math.max(1, glyph.width * 1.25 / 24)
                }
            }
        }
    }
    selected: connection.status.state === "Running"
    text: qsTr("Tailscale")
    property var pageFactory: null

    Native.TailnetStatus {
        id: connection
        observing: tile.visible && !!tile.Window.window && tile.Window.window.visible
        details: !!tile.page && tile.page.visible
    }
    onClicked: {
        if (!page) {
            const surface = tile.C.Overlay.overlay || tile.Window.window?.contentItem
            if (!surface) return
            if (!pageFactory)
                pageFactory = Qt.createComponent(Qt.resolvedUrl("Details.qml"), Component.PreferSynchronous, tile)
            if (pageFactory.status !== Component.Ready) {
                console.warn(pageFactory.errorString())
                return
            }
            page = pageFactory.createObject(tile, { "parent": surface, "link": connection })
        }
        if (page) page.open()
    }
    Connections {
        target: tile.page
        function onClosed() {
            const closedPage = tile.page
            tile.page = null
            closedPage.destroy()
        }
    }
}
