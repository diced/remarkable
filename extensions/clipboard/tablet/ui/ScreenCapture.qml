import QtQuick
import net.asivery.XoviMessageBroker 2.0
import "native" 1.0 as Native

Item {
    property string brokerDirectory: ""
    XoviMessageBroker {
        id: broker
        listeningFor: brokerDirectory.length ? ["screenshotComplete"] : []
        function onSignalReceived(name, path) {
            if (name !== "screenshotComplete" || !path.startsWith(brokerDirectory + "/")) return
            brokerDirectory = ""
            if (typeof Native.Link.screenshotCompleted === "function") Native.Link.screenshotCompleted(path)
        }
    }
    function capture() {
        const directory = Native.Link.prepareScreenshot()
        if (!directory.length) return false
        if (typeof Native.Link.startFastScreenshot === "function" && Native.Link.startFastScreenshot()) return true
        // Older bridges or an unavailable framebuffer provider use the installed rm-shot.
        brokerDirectory = directory
        if (broker.sendSimpleSignal("takeScreenshot", directory + ",0") === "success") return true
        brokerDirectory = ""
        Native.Link.cancelScreenshot()
        return false
    }
}
