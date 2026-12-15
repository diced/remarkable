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
            Native.Link.screenshotCompleted(path)
        }
    }
    function capture() {
        // Only the rm-shot fallback needs a temporary directory.
        const directory = Native.Link.startScreenshot()
        if (!directory.length) return
        brokerDirectory = directory
        if (broker.sendSimpleSignal("takeScreenshot", directory + ",0") === "success") return
        brokerDirectory = ""
        Native.Link.cancelScreenshot()
    }
}
