import Foundation

// The helper connection owns consent. This object owns work on one Mac
// pasteboard, including the expiry deadline that survives a disconnect.
final class ClipboardTransfers {
    private enum Cadence: TimeInterval {
        case active = 0.6, idle = 1, ownership = 2
    }

    private var cadence: Cadence?
    private let board: PasteboardBridge
    private let encoder = ClipboardEncoder()
    private var pollTimer: Timer?
    private var expiryTimer: Timer?
    private var quietPolls = 0
    private var observing = false
    private var preparing: Task<Void, Never>?
    private var active: Request?
    private var pending: Request?
    private weak var waiting: Request?

    private final class Request {
        let version: Int
        let manual: Bool
        let ttl: Int
        var deadline = Int64.max

        init(version: Int, manual: Bool, ttl: Int) {
            self.version = version
            self.manual = manual
            self.ttl = ttl
        }
    }

    var onReplacement: ((String) -> Void)?
    var onAutomaticCopy: ((Int) -> Void)?
    var enqueue: ((Data, Clip, (() -> Void)?) -> Bool)?
    var onFeedback: ((String, String) -> Void)?

    init(_ board: PasteboardBridge) {
        self.board = board
    }

    deinit {
        pollTimer?.invalidate()
        expiryTimer?.invalidate()
        preparing?.cancel()
    }

    func update(asleep: Bool, active: Bool, automatic: Bool) {
        let deadline = asleep ? nil : board.ownedExpiry
        scheduleExpiry(deadline)
        // Ignore changes made before opt-in, during a pause or while disconnected.
        if active && automatic && !observing { board.baseline() }
        observing = active && automatic
        if observing {
            if cadence != .idle { setCadence(.active) }
        } else {
            waiting = nil
            // Manual mode only checks if a received item has been replaced.
            setCadence(active && deadline != nil ? .ownership : nil)
        }
    }

    private func scheduleExpiry(_ deadline: Date?) {
        guard deadline != expiryTimer?.fireDate else { return }
        expiryTimer?.invalidate()
        expiryTimer = nil
        guard let deadline else { return }
        let timer = Timer(fire: deadline, interval: 0, repeats: false) { [weak self] _ in
            guard let self else { return }
            expiryTimer = nil
            board.expire()
            scheduleExpiry(board.ownedExpiry)
            if !observing && board.ownedExpiry == nil { setCadence(nil) }
        }
        expiryTimer = timer
        RunLoop.main.add(timer, forMode: .common)
    }

    private func setCadence(_ next: Cadence?) {
        guard cadence != next else { return }
        cadence = next
        quietPolls = 0
        pollTimer?.invalidate()
        pollTimer = nil
        guard let interval = next?.rawValue else { return }
        let timer = Timer(timeInterval: interval, repeats: true) { [weak self] _ in self?.poll() }
        timer.tolerance = interval * 0.15
        pollTimer = timer
        RunLoop.main.add(timer, forMode: .common)
    }

    private func poll() {
        guard cadence != nil else { return }
        let version = board.board.changeCount
        if let id = board.replacedID(at: version) {
            scheduleExpiry(nil)
            if !observing { setCadence(nil) }
            onReplacement?(id)
        }
        guard observing else { return }
        if version != board.count {
            quietPolls = 0
            setCadence(.active)
            onAutomaticCopy?(version)
        } else if cadence == .active {
            quietPolls += 1
            if quietPolls >= 16 { setCadence(.idle) }
        }
    }

    func invalidate() {
        observing = false
        cancelSend()
    }

    func cancelSend(_ reason: String? = nil) {
        let manual = (pending ?? active)?.manual == true
        pending = nil
        active = nil
        waiting = nil
        preparing?.cancel()
        if manual, let reason { report(reason) }
    }

    func send(manual: Bool, version: Int, ttl: Int) {
        if let latest = pending ?? active, latest.version == version, latest.manual || !manual { return }
        cancelSend(manual ? nil : "Clipboard changed before sending")
        guard board.beginCapture(manual: manual, at: version, deferred: preparing != nil) else {
            if manual { report("No shareable clipboard item") }
            return
        }
        // While ImageIO finishes the previous conversion, retain only the
        // new request. A second full-resolution screenshot can be 128 MiB.
        pending = Request(version: version, manual: manual, ttl: ttl)
        prepareLatest()
    }

    private func report(_ message: String, symbol: String = "exclamationmark.circle") {
        onFeedback?(message, symbol)
    }

    // A full writer retains only this request's version, intent and deadline.
    // Re-read from the same pasteboard version after checking consent again.
    private func retryAutomatic(_ request: Request) {
        guard waiting === request else { return }
        waiting = nil
        guard observing, request.deadline > Int64(Date().timeIntervalSince1970) else { return }
        pending = request
        prepareLatest()
    }

    private func prepareLatest() {
        guard preparing == nil, let request = pending else { return }
        pending = nil
        let manual = request.manual
        let version = request.version
        guard board.board.changeCount == version else {
            if manual { report("Clipboard changed. Try again.") }
            return
        }
        active = request
        let capture = board.capture(manual: manual, ttl: request.ttl, at: version)
        // AppKit may have entered a nested run loop during pasteboard access.
        guard active === request else { return }
        guard let source = capture else {
            active = nil
            if manual { report("No shareable clipboard item") }
            return
        }
        if manual && source.kind == "png" {
            report("Preparing image…", symbol: "photo")
        }
        preparing = Task { @MainActor [weak self, encoder] in
            let encoded = await encoder.encode(source, expiresBy: request.deadline)
            guard let self else { return }
            defer {
                self.active = nil
                self.preparing = nil
                if self.pending != nil {
                    DispatchQueue.main.async { [weak self] in self?.prepareLatest() }
                }
            }
            guard !Task.isCancelled else { return }
            guard let (clip, bytes) = encoded else {
                if manual { self.report("No shareable clipboard item") }
                return
            }
            let retry: (() -> Void)? = manual ? nil : { [weak self] in self?.retryAutomatic(request) }
            // Manual sends get a short, bounded wait with visible feedback.
            // Automatic sends wait on the writer instead of polling it.
            for wait in [0, 100, 200, 400, 800] {
                if wait > 0 {
                    try? await Task.sleep(nanoseconds: UInt64(wait) * 1_000_000)
                }
                guard !Task.isCancelled else { return }
                guard self.board.board.changeCount == version else {
                    if manual { self.report("Clipboard changed. Try again.") }
                    return
                }
                guard clip.expires > Int64(Date().timeIntervalSince1970) else { break }
                if self.enqueue?(bytes, clip, retry) == true {
                    self.board.didSend(clip)
                    if manual { self.report("Queued for reMarkable", symbol: "arrow.up.circle") }
                    return
                }
                if !manual {
                    request.deadline = clip.expires
                    self.waiting = request
                    return
                }
            }
            if manual { self.report("Couldn’t queue the clipboard item") }
        }
    }
}
