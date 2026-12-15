import AppKit

enum TrayAction: String, Encodable {
    case show, share, clipboard, settings, quit
    case send, reconnect, pause, cancel
}

final class Tray: NSObject {
    var onAction: ((TrayAction) -> Void)?
    private var item: NSStatusItem?
    private let menu = NSMenu(title: "rmcsv")
    private let share = NSMenuItem()
    private let status = NSMenuItem.sectionHeader(title: "Universal Clipboard")
    private let send = NSMenuItem()
    private let reconnect = NSMenuItem()
    private let pause = NSMenuItem()
    private let cancel = NSMenuItem()
    private let clipboard = NSMenuItem()

    override init() {
        super.init()
        menu.autoenablesItems = false
        add(NSMenuItem(), "Open rmcsv", .show, symbol: "macwindow")
        add(share, "Screen Share", .share, symbol: "rectangle.on.rectangle")
        menu.addItem(.separator())
        menu.addItem(status)
        add(send, "Send Clipboard", .send, symbol: "arrow.up.doc")
        add(reconnect, "Connect Now", .reconnect, symbol: "arrow.clockwise")
        add(pause, "Pause Sync", .pause, symbol: "pause")
        add(cancel, "Cancel", .cancel)
        add(clipboard, "Universal Clipboard…", .clipboard, symbol: "doc.on.clipboard")
        menu.addItem(.separator())
        add(NSMenuItem(), "Settings…", .settings, symbol: "gearshape", key: ",")
        add(NSMenuItem(), "Quit rmcsv", .quit, key: "q")
        setLibraryReady(false)
    }

    private func add(_ row: NSMenuItem, _ title: String, _ action: TrayAction,
                     symbol: String? = nil, key: String = "") {
        row.title = title
        row.target = self
        row.action = #selector(choose(_:))
        row.representedObject = action
        row.keyEquivalent = key
        if let symbol { row.image = NSImage(systemSymbolName: symbol, accessibilityDescription: nil) }
        menu.addItem(row)
    }

    @objc private func choose(_ row: NSMenuItem) {
        guard row.isEnabled, !row.isHidden, let action = row.representedObject as? TrayAction else { return }
        onAction?(action)
    }

    func setLibraryReady(_ ready: Bool) {
        share.isHidden = !ready
    }

    func remove() {
        guard let item else { return }
        menu.cancelTracking()
        NSStatusBar.system.removeStatusItem(item)
        self.item = nil
    }

    func update(_ snapshot: Snapshot) {
        guard snapshot.menuBar else { remove(); return }
        if item == nil {
            item = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
            item?.menu = menu
            item?.button?.setAccessibilityLabel("rmcsv")
        }
        // Update the existing native items in place, even while a menu
        // is tracking a click and the tablet connection changes.
        let state = snapshot.state
        let busy = state?.busy == true
        let paired = state?.selected != nil
        let connected = state?.connected == true
        let paused = state?.paused == true
        let symbol = state?.feedbackSymbol ?? (paused ? "pause.circle" : "book.closed")
        let image = NSImage(systemSymbolName: symbol, accessibilityDescription: "rmcsv")
        image?.isTemplate = true
        item?.button?.image = image
        let detail = state.map { $0.feedback.isEmpty ? $0.status : $0.feedback } ?? snapshot.reason
        item?.button?.toolTip = detail.map { "rmcsv · " + $0 } ?? "rmcsv"

        status.isHidden = !paired && !busy && snapshot.reason == nil && (state?.feedback.isEmpty ?? true)
        status.title = state.map(heading) ?? "Clipboard unavailable"
        status.toolTip = detail
        send.isHidden = !paired || busy || !connected
        send.isEnabled = state?.canSend == true
        reconnect.isHidden = !paired || busy || connected
        pause.isHidden = !paired || busy
        if connected {
            pause.title = paused ? "Resume Sync" : "Pause Sync"
        } else {
            pause.title = paused ? "Resume When Connected" : "Pause When Connected"
        }
        pause.image = NSImage(systemSymbolName: paused ? "play" : "pause", accessibilityDescription: nil)
        cancel.isHidden = !busy
        clipboard.title = paired ? "Clipboard Settings…" : "Universal Clipboard…"
    }

    private func heading(_ state: ClipboardStatus) -> String {
        if state.busy { return state.status }
        if !state.feedback.isEmpty { return state.feedback }
        guard let i = state.selected, state.devices.indices.contains(i) else { return state.status }
        let host = state.devices[i]
        let name = host.count > 26 ? "\(host.prefix(18))…\(host.suffix(7))" : host
        let mode: String
        if !state.connected { mode = state.status }
        else if state.paused { mode = "Paused" }
        else if !state.tabletReady { mode = "Waiting for tablet" }
        else { mode = state.automatic ? "Auto sync" : "Connected" }
        return "\(name) · \(mode)"
    }
}
