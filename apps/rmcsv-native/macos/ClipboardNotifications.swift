import AppKit
import UserNotifications

// The host receives an event only. No clipboard data, identifiers or device
// names reach Notification Center, even when previews are enabled.
final class ClipboardNotifications: NSObject, UNUserNotificationCenterDelegate {
    private let center: UNUserNotificationCenter
    private let changed: () -> Void
    private let preference = "clipboard.notifyOnReceive"
    private var wanted: Bool {
        get { UserDefaults.standard.object(forKey: preference) as? Bool ?? true }
        set { UserDefaults.standard.set(newValue, forKey: preference) }
    }
    enum Status: String, Encodable {
        case off, unrequested, on, quiet, blocked, failed
    }

    private enum Notice: String {
        case copy = "rmcsv.clipboard.received"
        case test = "rmcsv.clipboard.test"

        var message: String {
            switch self {
            case .copy: ClipboardController.copyMessage
            case .test: "Test notification"
            }
        }
    }

    private(set) var status: Status = .off {
        didSet { if status != oldValue { changed() } }
    }
    var onTestSent: (() -> Void)?
    private var checking = false
    private var ask = false
    private var pendingCopy: (() -> Bool)?
    private var pendingTest = false
    private var lastCopy: TimeInterval?

    init?(changed: @escaping () -> Void) {
        // Command-line builds may have no application identity.
        guard Bundle.main.bundleURL.pathExtension == "app", Bundle.main.bundleIdentifier != nil else { return nil }
        center = UNUserNotificationCenter.current()
        self.changed = changed
        super.init()
        center.delegate = self
        NotificationCenter.default.addObserver(self, selector: #selector(refresh(_:)),
            name: NSApplication.didBecomeActiveNotification, object: nil)
        refresh()
    }

    // A copy can arrive while the initial settings check or permission dialog is
    // still open. Keep one event per kind, never the clipboard item.
    @objc private func refresh(_ notification: Notification? = nil) {
        guard wanted, !checking else { return }
        checking = true
        Task { @MainActor [weak self, center] in
            var settings = await center.notificationSettings()
            if settings.authorizationStatus == .notDetermined, self?.ask == true {
                do {
                    _ = try await center.requestAuthorization(options: [.alert])
                    settings = await center.notificationSettings()
                } catch {
                    self?.finish(nil)
                    return
                }
            }
            self?.finish(settings)
        }
    }

    private func finish(_ settings: UNNotificationSettings?) {
        checking = false
        let isCurrent = pendingCopy
        let testRequested = pendingTest
        pendingCopy = nil
        pendingTest = false
        let requested = ask
        ask = false
        guard wanted else { return }
        guard let settings else { status = .failed; return }
        switch settings.authorizationStatus {
        case .notDetermined:
            status = requested ? .failed : .unrequested
            return
        case .authorized:
            status = settings.alertSetting == .disabled || settings.alertStyle == .none ? .quiet : .on
        case .provisional:
            status = .quiet
        default:
            status = .blocked
            return
        }
        // Permission can arrive after the clipboard has changed or expired.
        if isCurrent?() == true {
            lastCopy = ProcessInfo.processInfo.systemUptime
            deliver(.copy)
        }
        if testRequested { deliver(.test) }
    }

    func requestPermission() {
        guard wanted else { return }
        ask = true
        refresh()
    }

    func setEnabled(_ value: Bool) {
        wanted = value
        if value {
            requestPermission()
        } else {
            pendingCopy = nil
            pendingTest = false
            ask = false
            lastCopy = nil
            status = .off
        }
    }

    func openSettings() {
        guard let id = Bundle.main.bundleIdentifier,
            let url = URL(string: "x-apple.systempreferences:com.apple.Notifications-Settings.extension?id=\(id)")
        else { return }
        NSWorkspace.shared.open(url)
    }

    func copied(ifCurrent isCurrent: @escaping () -> Bool) {
        guard wanted else { return }
        if let lastCopy, ProcessInfo.processInfo.systemUptime - lastCopy < 1 { return }
        pendingCopy = isCurrent
        requestPermission()
    }

    func test() {
        guard wanted, !pendingTest else { return }
        pendingTest = true
        requestPermission()
    }

    private func deliver(_ notice: Notice) {
        let content = UNMutableNotificationContent()
        content.body = notice.message
        // A new copy replaces the previous entry in Notification Center.
        let request = UNNotificationRequest(identifier: notice.rawValue, content: content, trigger: nil)
        center.add(request) { [weak self] error in
            DispatchQueue.main.async { [weak self] in
                guard let self, self.wanted else { return }
                if error != nil {
                    if notice == .copy { self.lastCopy = nil }
                    self.status = .failed
                } else if notice == .test {
                    self.onTestSent?()
                }
            }
        }
    }

    func userNotificationCenter(_ center: UNUserNotificationCenter, willPresent notification: UNNotification,
                                withCompletionHandler completion: @escaping (UNNotificationPresentationOptions) -> Void) {
        completion(Notice(rawValue: notification.request.identifier) == nil ? [] : [.banner, .list])
    }
}
