import AppKit
import Network

struct ClipboardStatus: Encodable, Equatable {
    let status: String, feedback: String
    let feedbackSymbol: String?
    let tabletReady: Bool
    let devices: [String]
    let selected: Int?
    let connected: Bool, canReconnect: Bool, canSend: Bool, busy: Bool, automatic: Bool, paused: Bool
    let ttl: Int?
}

private enum Incoming: Decodable {
    case state(TabletState)
    case item(VerifiedClip?)
    case clear

    private enum Keys: String, CodingKey { case op }

    init(from decoder: Decoder) throws {
        let fields = try decoder.container(keyedBy: Keys.self)
        switch try fields.decode(String.self, forKey: .op) {
        case "state": self = .state(try TabletState(from: decoder))
        case "item": self = .item(VerifiedClip(try Clip(from: decoder)))
        case "clear": self = .clear
        default:
            throw DecodingError.dataCorruptedError(
                forKey: .op, in: fields, debugDescription: "Unknown message type")
        }
    }
}

private struct Delivery {
    let message: Incoming
    let version: Int?
    let automatic: Bool
    let generation: UInt64
}

final class ClipboardController: NSObject {
    static let copyMessage = "Copied from reMarkable"
    private let storage: Pairings
    private let discovery: Discovery
    private let board: PasteboardBridge
    private var policy: ClipboardPolicy
    private let transfers: ClipboardTransfers
    private var sharingGeneration: UInt64 = 0

    init(
        storage: Pairings = Pairings(), discovery: Discovery = Discovery(),
        board: PasteboardBridge = PasteboardBridge(), defaults: UserDefaults = .standard
    ) {
        self.storage = storage
        self.discovery = discovery
        self.board = board
        policy = ClipboardPolicy(defaults: defaults)
        transfers = ClipboardTransfers(board)
        pairing = PairingSession(storage: storage, dialogs: dialogs)
        super.init()
        pairing.onChange = { [weak self] in
            guard let self, self.onChange != nil else { return }
            self.notifyChange()
            if !self.busy { self.connectIfNeeded() }
        }
        board.onOwnershipLost = { [weak self] in
            guard let self, self.feedback == Self.copyMessage else { return }
            self.clearFeedback()
        }
        transfers.onReplacement = { [weak self] id in self?.command(["op": "clear", "id": id]) }
        transfers.onAutomaticCopy = { [weak self] version in self?.sendClipboard(manual: false, version: version) }
        transfers.onFeedback = { [weak self] text, symbol in self?.showFeedback(text, symbol: symbol) }
        transfers.enqueue = { [weak self] bytes, clip, retry in
            guard let self, self.canShare, clip.manual || self.policy.automatic else { return false }
            return self.channel?.send(bytes, expires: clip.expires, retry: retry) == true
        }
    }
    private var onChange: (() -> Void)?
    var onTabletCopy: ((@escaping () -> Bool) -> Void)?
    var onPaired: (() -> Void)?
    private var notificationPending = false
    private let dialogs = PairingDialogs()
    private var peers: [Peer] = []
    private var current: Peer? {
        guard let id = policy.activeID else { return nil }
        return peers.first { $0.id == id }
    }
    private var state: TabletState? { policy.state }
    private var channel: MessageChannel<Delivery>?
    private var connectedEndpoint: Endpoint?
    private let pairing: PairingSession
    private var busy: Bool { pairing.status != nil }
    private var connectionTimer: Timer?
    private var asleep = false
    private var displaysAsleep = false
    private var failures = 0
    private var connectedSince: TimeInterval?
    private var networkMonitor: NWPathMonitor?
    private var lastPath: NWPath?
    private var feedback = ""
    private var feedbackSymbol: String?
    private var feedbackTimer: Timer?

    private var canReconnect: Bool {
        current != nil && channel == nil && !busy && !asleep && !displaysAsleep && lastPath?.status != .unsatisfied
    }

    var clipboardStatus: ClipboardStatus {
        let id = policy.activeID
        return ClipboardStatus(
            status: status, feedback: feedback, feedbackSymbol: feedbackSymbol,
            tabletReady: state?.tablet == true, devices: peers.map(deviceName),
            selected: peers.firstIndex { $0.id == id }, connected: state != nil,
            canReconnect: canReconnect, canSend: canShare, busy: busy,
            automatic: policy.automaticSelection, paused: policy.paused, ttl: state?.ttl)
    }

    func perform(_ action: String, value: Int = 0, version: Int? = nil) {
        guard onChange != nil, !asleep else { return }
        if action == "cancel" {
            pairing.cancel()
            return
        }
        guard !busy, !dialogs.isModal else { return }
        switch action {
        case "send":
            guard canShare else { return }
            let currentVersion = board.board.changeCount
            if let version, version != currentVersion {
                showFeedback("Clipboard changed. Try again.")
                return
            }
            sendClipboard(manual: true, version: currentVersion)
        case "reconnect" where canReconnect:
            failures = 0
            connectIfNeeded()
        case "pause": togglePause()
        case "automatic": toggleAuto()
        case "ttl": setTTL(seconds: value)
        case "select" where peers.indices.contains(value): selectPeer(id: peers[value].id)
        case "pair": pair()
        case "unpair": unpair()
        case "address": address()
        default: break
        }
    }

    func start(onChange: @escaping () -> Void) throws {
        guard self.onChange == nil else { return }
        // Don't reset the selection or offer pairing against a partially read store.
        peers = try storage.load()
        self.onChange = onChange
        asleep = false
        displaysAsleep = false
        failures = 0
        if current == nil { policy.select(peers.first?.id) }
        notifyChange()
        discovery.changed = { [weak self] id in
            guard let self, self.channel == nil, self.current?.serviceID == id else { return }
            self.connectIfNeeded()
        }
        let center = NSWorkspace.shared.notificationCenter
        center.addObserver(
            self, selector: #selector(sleeping), name: NSWorkspace.willSleepNotification, object: nil)
        center.addObserver(
            self, selector: #selector(waking), name: NSWorkspace.didWakeNotification, object: nil)
        center.addObserver(
            self, selector: #selector(displaysSleeping), name: NSWorkspace.screensDidSleepNotification, object: nil)
        center.addObserver(
            self, selector: #selector(displaysWaking), name: NSWorkspace.screensDidWakeNotification, object: nil)
        connectIfNeeded()
    }

    func stop() {
        guard onChange != nil else { return }
        onChange = nil
        onTabletCopy = nil
        onPaired = nil
        asleep = true
        NSWorkspace.shared.notificationCenter.removeObserver(self)
        discovery.changed = nil
        stopWaiting()
        pairing.stop()
        drop()
        board.clearOwned()
        peers.removeAll()
    }
    // Display sleep need not put the Mac to sleep. Leave authenticated
    // transfers and ownership expiry intact, but stop polling and retries.
    @objc private func displaysSleeping() {
        displaysAsleep = true
        if channel == nil {
            connectionTimer?.invalidate()
            connectionTimer = nil
            stopWaiting()
        }
        updateClipboardWork()
    }
    @objc private func displaysWaking() {
        displaysAsleep = false
        guard !asleep else { return }
        failures = 0
        updateClipboardWork()
        connectIfNeeded()
    }
    @objc private func sleeping() {
        asleep = true
        pairing.cancel()
        stopWaiting()
        drop()
    }
    @objc private func waking() {
        asleep = false
        failures = 0
        board.expire()
        updateClipboardWork()
        connectIfNeeded()
    }

    private func timer(after delay: TimeInterval, selector: Selector) -> Timer {
        let result = Timer(timeInterval: delay, target: self, selector: selector, userInfo: nil, repeats: false)
        RunLoop.main.add(result, forMode: .common)
        return result
    }
    private func drop() {
        connectionTimer?.invalidate()
        connectionTimer = nil
        let old = channel
        channel = nil
        connectedEndpoint = nil
        connectedSince = nil
        policy.disconnect()
        clearFeedback()
        old?.received = nil
        old?.closed = nil
        old?.stop()
        resetSharing()
        updateClipboardWork()
    }
    @objc private func connectIfNeeded() {
        guard !asleep, !displaysAsleep, !busy, channel == nil, let peer = current else {
            if current == nil || asleep || displaysAsleep { stopWaiting() }
            return
        }
        if lastPath?.status == .unsatisfied { return }
        if peer.manualHost == nil { discovery.start() } else { discovery.stop() }
        let routes = discovery.endpoints(for: peer)
        guard !routes.isEmpty else { return }
        connectionTimer?.invalidate()
        connectionTimer = nil
        let route = routes[failures % routes.count]
        let c = MessageChannel<Delivery> { [weak self] in
            let start = DispatchQueue.main.sync {
                self.map { owner in
                    let ready = owner.canShare
                    return (ready ? owner.board.board.changeCount : nil,
                            ready && owner.policy.automatic, owner.sharingGeneration)
                }
            }
            guard let (version, automatic, generation) = start else { return nil }
            return { data in
                guard let message = try? JSONDecoder().decode(Incoming.self, from: data) else { return nil }
                return Delivery(message: message, version: version, automatic: automatic, generation: generation)
            }
        }
        channel = c
        c.received = { [weak self, weak c] delivery in
            guard let self, let c, self.channel === c else { return }
            self.receive(delivery)
        }
        c.closed = { [weak self, weak c] in
            guard let self, let c, self.channel === c else { return }
            self.failed()
        }
        do {
            try c.start(storage.arguments("sync", route, pin: peer.pin))
            connectedEndpoint = route
            connectionTimer = timer(after: 12, selector: #selector(handshakeTimedOut))
            notifyChange()
        } catch {
            failed()
        }
    }
    @objc private func handshakeTimedOut() {
        if state == nil && channel != nil { failed() }
    }
    // Observe route changes only while disconnected. A sleeping tablet should
    // not keep launching helpers when the Mac has no network to reach it.
    private func watchNetwork() {
        guard networkMonitor == nil else { return }
        let monitor = NWPathMonitor()
        networkMonitor = monitor
        monitor.pathUpdateHandler = { [weak self, weak monitor] path in
            guard let self, let monitor, self.networkMonitor === monitor else { return }
            let previous = self.lastPath
            self.lastPath = path
            guard self.channel == nil, !self.asleep else { return }
            if path.status == .unsatisfied {
                self.connectionTimer?.invalidate()
                self.connectionTimer = nil
                self.discovery.stop()
                self.clearFeedback()
            } else if previous != nil && previous != path {
                self.notifyChange()
                self.failures = 0
                self.connectIfNeeded()
            }
        }
        monitor.start(queue: .main)
    }

    private func stopWaiting() {
        discovery.stop()
        networkMonitor?.cancel()
        networkMonitor = nil
        lastPath = nil
    }

    private func failed() {
        // A tablet can accept the handshake and immediately drop the link.
        // Keep backing off until the session has actually stayed connected.
        if let connectedSince, ProcessInfo.processInfo.systemUptime - connectedSince >= 30 {
            failures = 0
        }
        drop()
        guard !asleep, !displaysAsleep, !busy, current != nil else {
            stopWaiting()
            return
        }
        watchNetwork()
        guard lastPath?.status != .unsatisfied else {
            discovery.stop()
            return
        }
        failures += 1
        let delay = min(60, pow(1.6, Double(min(failures, 9))))
        connectionTimer = timer(after: delay, selector: #selector(connectIfNeeded))
        connectionTimer?.tolerance = min(4, delay * 0.1)
    }

    private func updateClipboardWork() {
        let active = !asleep && !displaysAsleep && canShare
        transfers.update(asleep: asleep, active: active, automatic: active && policy.automatic)
    }

    private var canShare: Bool {
        policy.ready && channel != nil && !busy
    }
    private func command(_ object: [String: Any]) {
        guard let channel, let bytes = try? JSONSerialization.data(withJSONObject: object) else { return }
        if !channel.send(bytes) { failed() }
    }
    private func resetSharing() {
        sharingGeneration &+= 1
        channel?.invalidateQueuedItems()
        transfers.invalidate()
    }

    private func sendClipboard(manual: Bool, version: Int) {
        guard canShare, let state, manual || policy.automatic else { return }
        transfers.send(manual: manual, version: version, ttl: state.ttl)
    }

    private func receive(_ delivery: Delivery) {
        switch delivery.message {
        case .state(let next):
            guard (15...3600).contains(next.ttl) else {
                failed()
                return
            }
            guard policy.needsUpdate(next) else { return }
            if state?.auto != next.auto || state?.paused != next.paused ||
                state?.paired != next.paired || state?.ttl != next.ttl {
                resetSharing()
            }
            connectionTimer?.invalidate()
            connectionTimer = nil
            // The authenticated TLS connection owns this route now. Browse
            // again only if it drops or the user selects another device.
            stopWaiting()
            if state == nil {
                connectedSince = ProcessInfo.processInfo.systemUptime
                clearFeedback()
            }
            if let retry = policy.apply(next) { command(retry) }
            if policy.paused || !next.paired {
                board.clearOwned()
                clearFeedback()
            }
            updateClipboardWork()
            notifyChange()
        case .item(let verified):
            guard let verified else { return }
            let clip = verified.item
            // A pause or consent change during transfer invalidates the old
            // delivery, even if sharing has already been turned back on.
            guard let version = delivery.version, canShare, delivery.generation == sharingGeneration,
                clip.manual || (delivery.automatic && policy.automatic)
            else {
                board.discard(clip)
                command(["op": "clear", "id": clip.id])
                return
            }
            let receipt = board.accept(verified, at: version)
            switch receipt {
            case .copied:
                showFeedback(Self.copyMessage, symbol: "checkmark.circle")
                transfers.cancelSend("Tablet copy interrupted the send")
                updateClipboardWork()
                command(["op": "ack", "id": clip.id])
                onTabletCopy? { [weak board, id = clip.id] in board?.stillOwns(id) == true }
            case .ownedReplay:
                // A replay can need another receipt, never another banner.
                command(["op": "ack", "id": clip.id])
            case .discardedReplay, .superseded, .failed:
                board.discard(clip)
                command(["op": "clear", "id": clip.id])
                guard clip.manual else { return }
                if receipt == .superseded { showFeedback("Kept your newer clipboard item") }
                if receipt == .failed { showFeedback("Couldn’t copy the item. Send it again.") }
            }
        case .clear:
            board.clearOwned()
            updateClipboardWork()
        }
    }
    func showFeedback(_ message: String, symbol: String = "exclamationmark.circle") {
        feedback = message
        feedbackSymbol = symbol
        feedbackTimer?.invalidate()
        feedbackTimer = timer(after: 6, selector: #selector(clearFeedback))
        notifyChange()
    }
    @objc private func clearFeedback() {
        feedbackTimer?.invalidate()
        feedbackTimer = nil
        feedbackSymbol = nil
        feedback = ""
        notifyChange()
    }
    private func notifyChange() {
        guard onChange != nil, !notificationPending else { return }
        // A single action can change several fields. Publish once after it settles.
        notificationPending = true
        DispatchQueue.main.async { [weak self] in
            guard let self else { return }
            self.notificationPending = false
            self.onChange?()
        }
    }

    private var status: String {
        if let operation = pairing.status { return operation }
        if current == nil { return "No paired reMarkable" }
        if state == nil && channel != nil { return "Connecting to reMarkable…" }
        if state == nil && lastPath?.status == .unsatisfied { return "Waiting for a network connection" }
        guard let state else { return policy.paused ? "Paused · waiting for tablet" : "Waiting for reMarkable" }
        if let pending = policy.pendingPause, pending != state.paused {
            return pending ? "Pausing sync…" : "Resuming sync…"
        }
        if policy.paused { return "Synchronization paused" }
        return state.tablet ? "Connected to reMarkable" : "Connected · waiting for tablet UI"
    }
    private func deviceName(_ peer: Peer) -> String {
        let address = peer.manualHost ?? peer.host
        let duplicate = peers.contains { $0.id != peer.id && ($0.manualHost ?? $0.host) == address }
        guard duplicate, let index = peers.firstIndex(of: peer) else { return address }
        return "\(address) · \(index + 1)"
    }

    private func toggleAuto() {
        guard state != nil, !busy else { return }
        let change = policy.toggleAutomatic()
        resetSharing()
        if let enable = change { command(["op": "settings", "auto": enable]) }
        updateClipboardWork()
        clearFeedback()
    }
    private func togglePause() {
        guard current != nil, !busy else { return }
        let value = policy.togglePause()
        resetSharing()
        if value { board.clearOwned() }
        command(["op": "settings", "paused": value])
        updateClipboardWork()
        clearFeedback()
    }
    private func setTTL(seconds: Int) {
        guard state != nil, !busy, (15...3600).contains(seconds) else { return }
        command(["op": "settings", "ttl": seconds])
    }
    private func selectPeer(id: String) {
        guard !busy, id != policy.activeID, peers.contains(where: { $0.id == id }) else { return }
        board.clearOwned()
        drop()
        policy.select(id)
        notifyChange()
        failures = 0
        connectIfNeeded()
    }

    private func pair() {
        guard !busy, let host = dialogs.pairingAddress() else { return }
        stopWaiting()
        drop()
        pairing.pair(host: host, peers: peers) { [weak self] peer, updated in
            guard let self else { return }
            board.clearOwned()
            peers = updated
            policy.select(peer.id, freshPairing: true)
            failures = 0
            onPaired?()
            showFeedback("Paired with \(peer.host)", symbol: "checkmark.circle")
        }
    }

    private func address() {
        guard !busy, var p = current, let input = dialogs.connectionAddress(p.manualHost) else { return }
        let address = input.isEmpty ? nil : input
        guard address != p.manualHost else { return }
        p.manualHost = address
        let next = peers.map { $0.id == p.id ? p : $0 }
        do {
            try storage.save(next)
            peers = next
            drop()
            failures = 0
            connectIfNeeded()
        } catch { dialogs.notice("Couldn’t save address", "Check access to Application Support.") }
    }
    private func unpair() {
        guard !busy, let peer = current, let choice = dialogs.confirmUnpair(deviceName(peer)) else { return }
        let forget = { [weak self] in
            guard let self else { return }
            let next = peers.filter { $0.id != peer.id }
            do {
                try storage.save(next)
                board.clearOwned()
                drop()
                peers = next
                policy.forget(selecting: next.first?.id)
                failures = 0
            } catch { dialogs.notice("Couldn’t forget tablet", "Check access to Application Support and try again.") }
        }
        if choice == .thisMac {
            forget()
            notifyChange()
            connectIfNeeded()
            return
        }
        guard let route = connectedEndpoint ?? discovery.endpoints(for: peer).first else { return }
        stopWaiting()
        drop()
        pairing.unpair(peer, via: route, didUnpair: forget)
    }
}
