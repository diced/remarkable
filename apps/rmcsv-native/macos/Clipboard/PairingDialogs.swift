import AppKit

// Keep AppKit's nested modal loops and the modeless comparison window here.
// Only an explicit Codes Match click completes verification successfully.
final class PairingDialogs: NSObject, NSWindowDelegate {
    enum UnpairChoice { case both, thisMac }

    private var modalAlert: NSAlert?
    private var verification: NSAlert?
    private var completion: ((Bool) -> Void)?

    var isModal: Bool { modalAlert != nil }

    func dismissModal() {
        guard let alert = modalAlert, NSApp.modalWindow === alert.window else { return }
        NSApp.abortModal()
        alert.window.orderOut(nil)
    }

    private func runModal(_ alert: NSAlert) -> NSApplication.ModalResponse {
        modalAlert = alert
        defer { modalAlert = nil }
        return alert.runModal()
    }

    func pairingAddress() -> String? {
        askAddress("Pair a reMarkable",
                   "On your reMarkable, open PC sync → Pair PC. Enter an address shown there, or try remarkable.local on Wi-Fi.",
                   "remarkable.local", "Continue")
    }

    func connectionAddress(_ previous: String?) -> String? {
        askAddress("Connection address", "Leave blank for Bonjour, or enter a LAN or Tailscale IP or hostname.",
                   previous ?? "", "Save", allowAutomatic: true)
    }

    private func askAddress(_ title: String, _ note: String, _ initial: String, _ action: String,
                            allowAutomatic: Bool = false) -> String? {
        NSApp.activate(ignoringOtherApps: true)
        let alert = NSAlert()
        alert.messageText = title
        alert.informativeText = note
        let input = NSTextField(string: initial)
        input.frame = NSRect(x: 0, y: 0, width: 340, height: 26)
        alert.accessoryView = input
        alert.addButton(withTitle: action)
        alert.addButton(withTitle: "Cancel")
        alert.window.initialFirstResponder = input
        while runModal(alert) == .alertFirstButtonReturn {
            let value = input.stringValue.trimmingCharacters(in: .whitespacesAndNewlines)
            if validHost(value) || (allowAutomatic && value.isEmpty) { return value }
            alert.informativeText = "Enter the tablet’s IP address or hostname without a port or URL prefix."
            alert.layout()
        }
        return nil
    }

    func notice(_ title: String, _ message: String) {
        NSApp.activate(ignoringOtherApps: true)
        let alert = NSAlert()
        alert.messageText = title
        alert.informativeText = message
        _ = runModal(alert)
    }

    func confirmUnpair(_ name: String) -> UnpairChoice? {
        let alert = NSAlert()
        alert.messageText = "Unpair \(name)?"
        alert.informativeText = "Unpair Both revokes this Mac on the tablet. If the tablet is offline, you can forget it here and revoke the Mac later from the tablet’s PC sync panel."
        alert.addButton(withTitle: "Unpair Both")
        alert.addButton(withTitle: "Cancel")
        alert.addButton(withTitle: "Forget on This Mac")
        switch runModal(alert) {
        case .alertFirstButtonReturn: return .both
        case .alertThirdButtonReturn: return .thisMac
        default: return nil
        }
    }

    func showCode(_ code: String, completion: @escaping (Bool) -> Void) {
        let alert = NSAlert()
        alert.messageText = "Compare pairing codes"
        alert.informativeText = "If all eight digits match, choose Codes Match on both devices."
        let digits = NSTextField(labelWithString: "\(code.prefix(4))  \(code.suffix(4))")
        digits.font = .monospacedDigitSystemFont(ofSize: 28, weight: .semibold)
        digits.alignment = .center
        digits.frame = NSRect(x: 0, y: 0, width: 280, height: 42)
        alert.accessoryView = digits
        let approve = alert.addButton(withTitle: "Codes Match")
        let cancel = alert.addButton(withTitle: "Cancel")
        alert.layout()
        approve.target = self
        approve.action = #selector(approvePairing)
        approve.keyEquivalent = ""
        cancel.target = self
        cancel.action = #selector(cancelPairing)
        cancel.keyEquivalent = "\u{1b}"
        verification = alert
        self.completion = completion
        alert.window.delegate = self
        NSApp.activate(ignoringOtherApps: true)
        alert.window.center()
        alert.window.makeKeyAndOrderFront(nil)
    }

    func windowWillClose(_ notification: Notification) {
        guard let window = notification.object as? NSWindow, verification?.window === window else { return }
        verification = nil
        cancelPairing()
    }

    @objc private func approvePairing() { respond(true) }
    @objc private func cancelPairing() { respond(false) }

    private func respond(_ approved: Bool) {
        let reply = completion
        closeVerification()
        reply?(approved)
    }

    // Closing for timeout, sleep or teardown must not report a user decision.
    func closeVerification() {
        let alert = verification
        verification = nil
        completion = nil
        alert?.window.delegate = nil
        alert?.window.close()
    }
}
