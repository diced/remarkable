import AppKit
import ServiceManagement

private struct State: Decodable {
    let auto: Bool, paused: Bool, paired: Bool, tablet: Bool
    let ttl: Int
}

private enum Incoming: Decodable {
    case state(State)
    case item(Clip)
    case clear

    private enum Keys: String, CodingKey { case op }

    init(from decoder: Decoder) throws {
        let fields = try decoder.container(keyedBy: Keys.self)
        switch try fields.decode(String.self, forKey: .op) {
        case "state": self = .state(try State(from: decoder))
        case "item": self = .item(try Clip(from: decoder))
        case "clear": self = .clear
        default:
            throw DecodingError.dataCorruptedError(
                forKey: .op, in: fields, debugDescription: "Unknown message type")
        }
    }
}

final class AppDelegate: NSObject, NSApplicationDelegate, NSMenuDelegate, NSWindowDelegate {
    private let storage: Pairings
    private let discovery: Discovery
    private let board: PasteboardBridge
    private let defaults: UserDefaults
    private let encoder: JSONEncoder = {
        let encoder = JSONEncoder()
        // The wire limit allows standard Base64 plus a small JSON header.
        encoder.outputFormatting = .withoutEscapingSlashes
        return encoder
    }()

    init(
        storage: Pairings = Pairings(), discovery: Discovery = Discovery(),
        board: PasteboardBridge = PasteboardBridge(), defaults: UserDefaults = .standard
    ) {
        self.storage = storage
        self.discovery = discovery
        self.board = board
        self.defaults = defaults
        super.init()
    }
    private var peers: [Peer] = []
    private var current: Peer? { peers.first { $0.id == activeID } }
    private var activeID: String? {
        get { defaults.string(forKey: "selectedDeviceV2") }
        set { defaults.set(newValue, forKey: "selectedDeviceV2") }
    }
    private var state: State?
    private var channel: Channel?
    private var connectedEndpoint: Endpoint?
    private var operation: Channel?
    private var operationTimer: Timer?
    private var verification: NSAlert?
    private var confirmCode: (() -> Void)?
    private var cancelled = false
    private var busy: Bool { operation != nil }
    private var icon: NSStatusItem!
    private var connectionTimer: Timer?, clipboardTimer: Timer?, expiryTimer: Timer?
    private var quietPolls = 0
    private var asleep = false
    private var failures = 0
    private var feedback = ""
    private var pendingPause: Bool? {
        get { defaults.object(forKey: "pauseIntent-" + (activeID ?? "")) as? Bool }
        set { defaults.set(newValue, forKey: "pauseIntent-" + (activeID ?? "")) }
    }
    private var paused: Bool { pendingPause ?? state?.paused ?? false }

    func applicationDidFinishLaunching(_ notification: Notification) {
        signal(SIGPIPE, SIG_IGN)
        NSApp.setActivationPolicy(.accessory)
        do { peers = try storage.load() }
        catch { feedback = "Couldn’t read the saved pairings in Application Support." }
        if peers.isEmpty, storage.legacyHost != nil { feedback = "Pair again to use the direct clipboard connection." }
        if current == nil { activeID = peers.first?.id }
        icon = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
        let menu = NSMenu()
        menu.delegate = self
        menu.autoenablesItems = false
        icon.menu = menu
        refreshIcon()
        discovery.changed = { [weak self] id in
            guard let self, self.channel == nil, self.current?.serviceID == id else { return }
            self.connectIfNeeded()
        }
        let center = NSWorkspace.shared.notificationCenter
        center.addObserver(
            self, selector: #selector(sleeping), name: NSWorkspace.willSleepNotification, object: nil)
        center.addObserver(
            self, selector: #selector(waking), name: NSWorkspace.didWakeNotification, object: nil)
        connectIfNeeded()
    }
    func applicationWillTerminate(_ notification: Notification) {
        asleep = true
        cancelManagement()
        discovery.stop()
        drop()
        board.clearOwned()
    }
    @objc private func sleeping() {
        asleep = true
        cancelManagement()
        discovery.stop()
        drop()
    }
    @objc private func waking() {
        asleep = false
        failures = 0
        board.expire()
        updateClipboardWork()
        connectIfNeeded()
    }

    private func timer(after delay: TimeInterval, selector: Selector, repeats: Bool = false) -> Timer {
        let result = Timer(
            timeInterval: max(0, delay), target: self, selector: selector, userInfo: nil, repeats: repeats)
        if repeats { result.tolerance = 0.1 }
        RunLoop.main.add(result, forMode: .common)
        return result
    }
    private func drop() {
        connectionTimer?.invalidate()
        connectionTimer = nil
        let old = channel
        channel = nil
        connectedEndpoint = nil
        state = nil
        old?.stop()
        board.baseline()
        updateClipboardWork()
        refreshIcon()
    }
    @objc private func connectIfNeeded() {
        if !asleep, let peer = current, peer.manualHost == nil {
            discovery.start()
        } else {
            discovery.stop()
        }
        guard !asleep, !busy, channel == nil, let peer = current else { return }
        let routes = discovery.endpoints(for: peer)
        guard !routes.isEmpty else { return }
        connectionTimer?.invalidate()
        connectionTimer = nil
        let route = routes[failures % routes.count]
        let c = Channel()
        channel = c
        c.received = { [weak self, weak c] data in
            guard let self, let c, self.channel === c else { return }
            self.receive(data)
        }
        c.closed = { [weak self, weak c] in
            guard let self, let c, self.channel === c else { return }
            self.failed()
        }
        do {
            try c.start(storage.arguments("sync", route, pin: peer.pin))
            connectedEndpoint = route
            connectionTimer = timer(after: 12, selector: #selector(handshakeTimedOut))
        } catch {
            failed()
        }
    }
    @objc private func handshakeTimedOut() {
        if state == nil && channel != nil { failed() }
    }
    private func failed() {
        drop()
        guard !asleep, !busy, current != nil else { return }
        failures += 1
        let delay = min(20, pow(1.6, Double(min(failures, 8))))
        connectionTimer = timer(after: delay, selector: #selector(connectIfNeeded))
    }

    private func startPolling(every interval: TimeInterval) {
        clipboardTimer?.invalidate()
        quietPolls = 0
        clipboardTimer = timer(after: interval, selector: #selector(pollClipboard), repeats: true)
    }
    private func updateClipboardWork() {
        expiryTimer?.invalidate()
        expiryTimer = nil
        if !asleep, let deadline = board.ownedExpiry {
            expiryTimer = timer(after: deadline.timeIntervalSinceNow, selector: #selector(expireClipboard))
        }
        if !asleep && !busy && canShare && (state?.auto == true || board.ownedExpiry != nil) {
            if clipboardTimer == nil { startPolling(every: 0.6) }
        } else {
            clipboardTimer?.invalidate()
            clipboardTimer = nil
        }
    }
    @objc private func expireClipboard() {
        board.expire()
        updateClipboardWork()
    }
    @objc private func pollClipboard() {
        guard canShare, let state else { return }
        let version = board.board.changeCount
        let changed = version != board.count
        if let id = board.replacedID(at: version) {
            command(["op": "clear", "id": id])
            updateClipboardWork()
        }
        guard changed else {
            if clipboardTimer?.timeInterval == 0.6 {
                quietPolls += 1
                if quietPolls >= 16 { startPolling(every: 1.0) }
            }
            return
        }
        quietPolls = 0
        if state.auto, let clip = board.read(manual: false, ttl: state.ttl, at: version) {
            send(clip)
        }
        if let interval = clipboardTimer?.timeInterval, interval > 0.6 { startPolling(every: 0.6) }
    }
    private var canShare: Bool { state?.paired == true && channel != nil && !paused && !busy }
    private func command(_ object: [String: Any]) {
        if let bytes = try? JSONSerialization.data(withJSONObject: object) { channel?.send(bytes) }
    }
    private func send(_ clip: Clip) {
        if let data = try? encoder.encode(clip), channel?.send(data) == true {
            board.didSend(clip)
            if clip.manual { feedback = "Queued for reMarkable" }
        } else if clip.manual {
            feedback = "Couldn’t queue the clipboard item"
        }
    }
    private func receive(_ data: Data) {
        guard let message = try? JSONDecoder().decode(Incoming.self, from: data) else {
            failed()
            return
        }
        switch message {
        case .state(let next):
            guard (15...3600).contains(next.ttl) else {
                failed()
                return
            }
            if state?.auto != next.auto || state?.paused != next.paused { board.baseline() }
            connectionTimer?.invalidate()
            connectionTimer = nil
            state = next
            failures = 0
            if let pending = pendingPause {
                if pending != next.paused {
                    command(["op": "settings", "paused": pending])
                } else {
                    pendingPause = nil
                }
            }
            if paused { board.clearOwned() }
            updateClipboardWork()
            refreshIcon()
        case .item(let clip):
            if canShare, clip.manual || state?.auto == true,
                board.stillOwns(clip.id) || board.accept(clip)
            {
                updateClipboardWork()
                command(["op": "ack", "id": clip.id])
            }
        case .clear:
            board.clearOwned()
            updateClipboardWork()
        }
    }
    private func refreshIcon() {
        guard let button = icon?.button else { return }
        let symbol = paused ? "pause.circle" : "list.clipboard"
        button.image = NSImage(systemSymbolName: symbol, accessibilityDescription: "reMarkable Clipboard")
        button.image?.isTemplate = true
        button.toolTip = status
        button.setAccessibilityLabel("reMarkable Clipboard")
    }
    private var status: String {
        if busy { return "Updating pairing…" }
        if current == nil { return "No paired reMarkable" }
        if paused { return "Synchronization paused" }
        guard let state else { return "Waiting for reMarkable" }
        return state.tablet ? "Connected to reMarkable" : "Connected · waiting for tablet UI"
    }
    private func entry(_ menu: NSMenu, _ title: String, _ selector: Selector? = nil, enabled: Bool = true)
        -> NSMenuItem
    {
        let item = NSMenuItem(title: title, action: selector, keyEquivalent: "")
        item.target = self
        item.isEnabled = enabled && selector != nil
        menu.addItem(item)
        return item
    }
    func menuNeedsUpdate(_ menu: NSMenu) {
        menu.removeAllItems()
        _ = entry(menu, status)
        if !feedback.isEmpty { _ = entry(menu, feedback) }
        if busy { _ = entry(menu, "Cancel Pairing Operation", #selector(cancelManagement)) }
        menu.addItem(.separator())
        _ = entry(menu, "Send to reMarkable", #selector(manualSend), enabled: canShare)
        entry(menu, "Automatic Sync", #selector(toggleAuto), enabled: state != nil && !busy).state =
            state?.auto == true ? .on : .off
        entry(menu, "Pause Synchronization", #selector(togglePause), enabled: current != nil && !busy).state =
            paused ? .on : .off
        let expiry = NSMenu()
        for seconds in [15, 30, 60, 120, 300, 900, 3600] {
            let label = seconds < 60 ? "\(seconds) seconds" : "\(seconds/60) min"
            let i = entry(expiry, label, #selector(setTTL(_:)), enabled: state != nil)
            i.tag = seconds
            i.state = state?.ttl == seconds ? .on : .off
        }
        let expireItem = entry(menu, "Expire Shared Items After")
        expireItem.submenu = expiry
        expireItem.isEnabled = state != nil
        menu.addItem(.separator())
        let devices = NSMenu()
        for p in peers {
            let i = entry(devices, p.host, #selector(selectPeer(_:)), enabled: !busy)
            i.representedObject = p.id
            i.state = activeID == p.id ? .on : .off
        }
        _ = entry(devices, "Pair reMarkable…", #selector(pair), enabled: !busy)
        if current != nil {
            _ = entry(devices, "Connection Address…", #selector(address), enabled: !busy)
            _ = entry(devices, "Unpair Selected Device…", #selector(unpair), enabled: !busy)
        }
        let deviceItem = entry(menu, "Paired Devices")
        deviceItem.submenu = devices
        deviceItem.isEnabled = true
        if current == nil { _ = entry(menu, "Pair reMarkable…", #selector(pair), enabled: !busy) }
        entry(menu, "Launch at Login", #selector(login)).state =
            SMAppService.mainApp.status == .enabled ? .on : .off
        _ = entry(menu, "Quit", #selector(quit))
    }
    @objc private func manualSend() {
        guard canShare, let s = state else { return }
        if let clip = board.read(manual: true, ttl: s.ttl) {
            send(clip)
        } else {
            feedback = "No shareable clipboard item"
        }
    }
    @objc private func toggleAuto() { if let s = state { command(["op": "settings", "auto": !s.auto]) } }
    @objc private func togglePause() {
        let value = !paused
        pendingPause = value
        board.baseline()
        if value { board.clearOwned() }
        command(["op": "settings", "paused": value])
        updateClipboardWork()
        refreshIcon()
    }
    @objc private func setTTL(_ sender: NSMenuItem) { command(["op": "settings", "ttl": sender.tag]) }
    @objc private func selectPeer(_ sender: NSMenuItem) {
        guard let id = sender.representedObject as? String, id != activeID else { return }
        board.clearOwned()
        drop()
        activeID = id
        feedback = ""
        failures = 0
        connectIfNeeded()
    }
    private func ask(_ title: String, _ note: String, _ initial: String, _ action: String) -> String? {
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
        return alert.runModal() == .alertFirstButtonReturn
            ? input.stringValue.trimmingCharacters(in: .whitespacesAndNewlines) : nil
    }
    private func notice(_ title: String, _ message: String) {
        NSApp.activate(ignoringOtherApps: true)
        let alert = NSAlert()
        alert.messageText = title
        alert.informativeText = message
        alert.runModal()
    }
    private func closeVerification() {
        let alert = verification
        verification = nil
        confirmCode = nil
        alert?.window.delegate = nil
        alert?.window.close()
    }

    private func showCode(_ code: String, confirm: @escaping () -> Void) {
        let alert = NSAlert()
        alert.messageText = "Compare pairing code \(code)"
        alert.informativeText = "Check all eight digits on your reMarkable. If they match, approve on the tablet and choose Codes Match here."
        let approve = alert.addButton(withTitle: "Codes Match")
        let cancel = alert.addButton(withTitle: "Cancel")
        alert.layout()
        approve.target = self
        approve.action = #selector(approvePairing)
        approve.keyEquivalent = ""
        cancel.target = self
        cancel.action = #selector(cancelManagement)
        cancel.keyEquivalent = "\u{1b}"
        verification = alert
        confirmCode = confirm
        alert.window.delegate = self
        NSApp.activate(ignoringOtherApps: true)
        alert.window.center()
        alert.window.makeKeyAndOrderFront(nil)
    }

    func windowWillClose(_ notification: Notification) {
        guard let window = notification.object as? NSWindow, verification?.window === window else { return }
        verification = nil
        confirmCode = nil
        cancelManagement()
    }

    @objc private func approvePairing() {
        let confirm = confirmCode
        closeVerification()
        confirm?()
    }

    @objc private func cancelManagement() {
        guard let operation else { return }
        cancelled = true
        closeVerification()
        operation.stop()
    }

    @objc private func managementTimedOut() {
        closeVerification()
        operation?.stop()
    }

    private func manage(_ arguments: [String], receive: @escaping (Channel, Data) -> Void = { _, _ in },
                        finish: @escaping (Bool) -> Void) {
        let helper = Channel(limit: 4096)
        operation = helper
        cancelled = false
        drop()
        helper.received = { [weak self, weak helper] data in
            guard let self, let helper, self.operation === helper, !self.cancelled else { return }
            receive(helper, data)
        }
        helper.closed = { [weak self, weak helper] in
            guard let self, let helper, self.operation === helper else { return }
            self.operation = nil
            self.operationTimer?.invalidate()
            self.operationTimer = nil
            self.closeVerification()
            if !self.cancelled { finish(helper.succeeded) }
            self.refreshIcon()
            self.connectIfNeeded()
        }
        do {
            try helper.start(arguments)
            operationTimer = timer(after: 15, selector: #selector(managementTimedOut))
        } catch {
            operation = nil
            notice("Clipboard helper unavailable", "Open the complete RMClipboard.app bundle and try again.")
            refreshIcon()
            connectIfNeeded()
        }
    }

    @objc private func pair() {
        guard !busy, let host = ask("Pair a reMarkable",
            "On the tablet, open PC sync and choose Pair PC. Enter its LAN or Tailscale address here.",
            storage.legacyHost ?? "remarkable.local", "Continue") else { return }
        guard validHost(host) else { notice("Invalid address", "Enter a tablet hostname or IP address."); return }

        var candidate: Peer?
        var confirmed = false
        var paired = false
        var staged: Pairings.Prepared?
        var storageError = false
        let endpoint = Endpoint(host: host, port: 48723)
        manage(storage.arguments("pair", endpoint), receive: { [self] helper, data in
            guard let reply = try? JSONDecoder().decode(PairingReply.self, from: data), reply.hasValidPin
            else { helper.stop(); return }
            switch reply.op {
            case "verify" where candidate == nil:
                guard let code = reply.verificationCode else { helper.stop(); return }
                let peer = Peer(pin: reply.pin, host: host)
                candidate = peer
                operationTimer?.invalidate()
                operationTimer = timer(after: 120, selector: #selector(managementTimedOut))
                showCode(code) { [self] in
                    do {
                        staged = try storage.prepare(peers.filter { $0.pin != peer.pin } + [peer])
                    } catch {
                        storageError = true
                        helper.stop()
                        return
                    }
                    confirmed = helper.send(Data("{\"op\":\"confirm\"}".utf8))
                    if !confirmed { helper.stop() }
                }
            case "paired" where confirmed && candidate?.pin == reply.pin && !paired:
                paired = true
            default:
                helper.stop()
            }
        }, finish: { [self] succeeded in
            if storageError {
                notice("Couldn’t save pairing", "Check access to Application Support and try pairing again.")
                return
            }
            guard succeeded, paired, let peer = candidate, let staged else {
                notice("Pairing didn’t finish", "Reopen pairing on the tablet and check its address and the code on both screens. If the tablet already shows a paired computer, use its Forget control before retrying.")
                return
            }
            do {
                try staged.commit()
                board.clearOwned()
                peers = peers.filter { $0.pin != peer.pin } + [peer]
                activeID = peer.id
                feedback = "Paired with \(peer.host)"
                failures = 0
            } catch {
                notice("Couldn’t save pairing", "Check access to Application Support, then forget this Mac on the tablet and pair again.")
            }
        })
    }
    @objc private func address() {
        guard var p = current,
            let input = ask(
                "Connection address", "Leave blank for Bonjour, or enter a LAN or Tailscale IP or hostname.",
                p.manualHost ?? "", "Save")
        else { return }
        guard input.isEmpty || validHost(input) else {
            notice("Invalid address", "Enter a hostname or IP address.")
            return
        }
        p.manualHost = input.isEmpty ? nil : input
        let next = peers.map { $0.id == p.id ? p : $0 }
        do {
            try storage.save(next)
            peers = next
            drop()
            failures = 0
            connectIfNeeded()
        } catch { notice("Couldn’t save address", "Check access to Application Support.") }
    }
    @objc private func unpair() {
        guard !busy, let peer = current else { return }
        let alert = NSAlert()
        alert.messageText = "Unpair \(peer.host)?"
        alert.informativeText = "Unpair Both revokes this Mac on the tablet. If the tablet is offline, you can forget it here and revoke the Mac later from the tablet’s PC sync panel."
        alert.addButton(withTitle: "Unpair Both")
        alert.addButton(withTitle: "Cancel")
        alert.addButton(withTitle: "Forget on This Mac")
        let answer = alert.runModal()
        guard answer == .alertFirstButtonReturn || answer == .alertThirdButtonReturn else { return }
        let forget = { [self] in
            let next = peers.filter { $0.id != peer.id }
            do {
                try storage.save(next)
                board.clearOwned()
                drop()
                pendingPause = nil
                peers = next
                activeID = next.first?.id
                feedback = ""
                failures = 0
            } catch { notice("Couldn’t forget tablet", "Check access to Application Support and try again.") }
        }
        if answer == .alertThirdButtonReturn {
            forget()
            refreshIcon()
            connectIfNeeded()
            return
        }
        guard let route = connectedEndpoint ?? discovery.endpoints(for: peer).first else { return }
        manage(storage.arguments("unpair", route, pin: peer.pin)) { [self] succeeded in
            if succeeded { forget() }
            else { notice("Couldn’t revoke pairing", "Reconnect through the LAN or Tailscale and try again. You can also forget this Mac from the tablet’s PC sync panel.") }
        }
    }
    @objc private func login() {
        do {
            if SMAppService.mainApp.status == .enabled {
                try SMAppService.mainApp.unregister()
            } else {
                try SMAppService.mainApp.register()
            }
            if SMAppService.mainApp.status == .requiresApproval { SMAppService.openSystemSettingsLoginItems() }
        } catch {
            notice(
                "Launch at login unavailable",
                "Place RMClipboard.app in Applications and check Login Items in System Settings.")
        }
    }
    @objc private func quit() { NSApp.terminate(nil) }
}
