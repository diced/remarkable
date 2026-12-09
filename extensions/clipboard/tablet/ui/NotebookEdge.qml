import QtQuick

Item {
    id: edge
    signal openRequested()
    property bool armed: false

    // Passively observe a downward finger swipe from the top edge. Taps and pen input pass through.
    PointHandler {
        id: finger
        acceptedDevices: PointerDevice.TouchScreen
        target: null
        readonly property point current: point.scenePosition
        onCurrentChanged: {
            if (!active) return
            const origin = point.scenePressPosition
            const dy = current.y - origin.y
            if (dy >= 52 && Math.abs(current.x - origin.x) < dy * 0.65)
                edge.armed = true
        }
        onActiveChanged: {
            if (!active && edge.armed) {
                edge.armed = false
                Qt.callLater(edge.openRequested)
            } else if (active) {
                edge.armed = false
            }
        }
    }
}
