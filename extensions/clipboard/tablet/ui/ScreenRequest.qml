import QtQuick
import "native" 1.0 as Native

Item {
    function request() { Native.Actions.requestScreenshot() }
}
