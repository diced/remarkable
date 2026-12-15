import AppKit

// GPUI receives settings and status. Synced payloads stay in the AppKit controller.
public typealias ClipboardObserver = @convention(c) (UnsafePointer<UInt8>, Int) -> Void

struct Snapshot: Encodable, Equatable {
    let enabled: Bool
    let menuBar: Bool
    // Standalone command-line builds cannot register for notifications.
    let notifications: ClipboardNotifications.Status?
    let reason: String?
    let state: ClipboardStatus?
}

private final class ClipboardHost {
    static let shared = ClipboardHost()
    private let enabledKey = "universalClipboardEnabled"
    private let tray = Tray()
    private var menuBar: Bool {
        get { UserDefaults.standard.bool(forKey: "showInMenuBar") }
        set { UserDefaults.standard.set(newValue, forKey: "showInMenuBar") }
    }
    private var observer: ClipboardObserver?
    private var controller: ClipboardController?
    private var notifications: ClipboardNotifications?
    private var previous: Snapshot?
    private var reason: String?

    private var enabled: Bool {
        get { UserDefaults.standard.bool(forKey: enabledKey) }
        set { UserDefaults.standard.set(newValue, forKey: enabledKey) }
    }

    func start(_ observer: @escaping ClipboardObserver) {
        self.observer = observer
        tray.onAction = { [weak self] action in self?.handle(action) }
        previous = nil
        reconcile()
    }

    func stop() {
        observer = nil
        tray.remove()
        previous = nil
        controller?.stop()
        controller = nil
        notifications = nil
    }

    private func publish() {
        let snapshot = Snapshot(enabled: enabled, menuBar: menuBar, notifications: notifications?.status,
                                reason: reason, state: controller?.clipboardStatus)
        guard snapshot != previous, let data = try? JSONEncoder().encode(snapshot) else { return }
        previous = snapshot
        tray.update(snapshot)
        emit(data)
    }

    private func emit(_ data: Data) {
        guard let observer else { return }
        data.withUnsafeBytes { buffer in
            if let base = buffer.bindMemory(to: UInt8.self).baseAddress {
                observer(base, buffer.count)
            }
        }
    }

    private func reconcile() {
        guard observer != nil else { return }
        reason = nil
        if enabled && rmcsvCredentialAvailable() == 0 {
            reason = "Clipboard pairing requires a Mac with a Secure Enclave."
        } else if enabled && clipboardHelper.map({ FileManager.default.isExecutableFile(atPath: $0.path) }) != true {
            reason = "The connection helper is missing. Open the complete rmcsv.app bundle."
        }
        if !enabled || reason != nil {
            controller?.stop()
            controller = nil
            notifications = nil
        } else if controller == nil {
            let clipboard = ClipboardController()
            do {
                try clipboard.start { [weak self] in self?.publish() }
                notifications = ClipboardNotifications { [weak self] in self?.publish() }
                notifications?.onTestSent = { [weak clipboard] in
                    clipboard?.showFeedback("Test sent to macOS", symbol: "bell")
                }
                clipboard.onTabletCopy = { [weak self] isCurrent in
                    self?.notifications?.copied(ifCurrent: isCurrent)
                }
                clipboard.onPaired = { [weak self] in self?.notifications?.requestPermission() }
                controller = clipboard
            } catch {
                reason = "Couldn’t read the saved pairings. Check access to Application Support and retry."
            }
        }
        publish()
    }

    func setLibraryReady(_ ready: Bool) {
        tray.setLibraryReady(ready)
    }

    private func handle(_ action: TrayAction) {
        switch action {
        case .send, .reconnect, .pause, .cancel:
            controller?.perform(action.rawValue)
        case .show, .share, .clipboard, .settings, .quit:
            if let data = try? JSONEncoder().encode(action) { emit(data) }
        }
    }

    func perform(_ action: String, value: Int, version: Int? = nil) {
        guard observer != nil else { return }
        switch action {
        case "enable", "disable":
            enabled = action == "enable"
            reconcile()
            if enabled { notifications?.requestPermission() }
        case "notifications":
            notifications?.setEnabled(value != 0)
        case "testNotification":
            notifications?.test()
        case "notificationSettings":
            notifications?.openSettings()
        case "menuBar":
            menuBar = value != 0
            publish()
        case "retry":
            reconcile()
        default:
            controller?.perform(action, value: value, version: version)
        }
    }
}

@_cdecl("rmcsv_clipboard_start")
public func startClipboard(_ observer: @escaping ClipboardObserver) {
    ClipboardHost.shared.start(observer)
}

@_cdecl("rmcsv_clipboard_stop")
public func stopClipboard() {
    ClipboardHost.shared.stop()
}

@_cdecl("rmcsv_tray_library_ready")
public func trayLibraryReady(_ ready: Bool) {
    ClipboardHost.shared.setLibraryReady(ready)
}

@_cdecl("rmcsv_clipboard_action")
public func clipboardAction(_ name: UnsafePointer<CChar>, _ value: Int32) {
    let action = String(cString: name)
    let version = action == "send" ? pasteboardVersion() : nil
    // AppKit may enter a modal run loop. Release GPUI's current window borrow first.
    DispatchQueue.main.async {
        ClipboardHost.shared.perform(action, value: Int(value), version: version)
    }
}

// A render can take long enough for another app to take the pasteboard.
// Compare the version again after preparing the item, just before replacing it.
@_cdecl("rmcsv_pasteboard_version")
public func pasteboardVersion() -> Int {
    NSPasteboard.general.changeCount
}

@_cdecl("rmcsv_copy_page")
public func copyPage(_ version: Int, _ png: UnsafePointer<UInt8>, _ count: Int) -> Int32 {
    let board = NSPasteboard.general
    let item = NSPasteboardItem()
    guard item.setData(Data(bytes: png, count: count), forType: .png) else { return 0 }
    guard board.changeCount == version else { return -1 }
    board.clearContents()
    return board.writeObjects([item]) ? 1 : 0
}
