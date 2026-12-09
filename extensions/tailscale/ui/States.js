.pragma library
function title(state) {
    switch (state) {
    case "Running": return qsTr("Connected")
    case "Stopped": return qsTr("Disconnected")
    case "Starting": return qsTr("Connecting…")
    case "Offline": return qsTr("Offline")
    case "NeedsLogin": return qsTr("Sign-in required")
    case "NeedsMachineAuth": return qsTr("Approval needed")
    case "InUseOtherUser": return qsTr("In use by another user")
    case "Denied": return qsTr("Access denied")
    case "Unavailable": return qsTr("Service unavailable")
    case "Invalid": return qsTr("Status unavailable")
    case "Loading": case "NoState": return qsTr("Checking…")
    default: return qsTr("Status unknown")
    }
}
function hint(state) {
    switch (state) {
    case "Unavailable": return qsTr("Check that the Vellum Tailscale service is running.")
    case "Denied": return qsTr("The local Tailscale service denied access to its status.")
    case "NeedsLogin": return qsTr("Sign in with the Tailscale CLI on this tablet.")
    case "NeedsMachineAuth": return qsTr("Approve this tablet in your Tailscale admin console.")
    case "Stopped": return qsTr("Connect to see devices on your tailnet.")
    case "Offline": return qsTr("Tailscale is enabled. Check the tablet’s network connection.")
    case "Invalid": return qsTr("The local service returned an unreadable status.")
    default: return ""
    }
}
// Ark CellItem renders its label as StyledText.
function cellText(value) {
    return String(value || "").replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;")
}
function peerState(peer) {
    if (!peer.online) return qsTr("Offline")
    if (!peer.active) return qsTr("Online")
    switch (peer.path) {
    case "direct": return qsTr("Active · Direct")
    case "relay": return qsTr("Active · Relay")
    case "peer-relay": return qsTr("Active · Peer relay")
    default: return qsTr("Active")
    }
}
