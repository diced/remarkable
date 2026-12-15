import Foundation

// One management helper runs at a time. A pairing is staged only after the
// user confirms the code here, then committed when the tablet confirms too.
final class PairingSession {
    private enum Step {
        case connecting
        case comparing
        case confirmed(Peer, [Peer], Pairings.Prepared)
        case saved
        case storageFailed
    }

    private let storage: Pairings
    private let dialogs: PairingDialogs
    private var operation: Channel?
    private var timeout: Timer?
    private var cancelled = false
    private(set) var status: String? {
        didSet { onChange?() }
    }
    var onChange: (() -> Void)?

    init(storage: Pairings, dialogs: PairingDialogs) {
        self.storage = storage
        self.dialogs = dialogs
    }

    func pair(host: String, peers: [Peer], didPair: @escaping (Peer, [Peer]) -> Void) {
        let endpoint = Endpoint(host: host, port: 48723)
        var step = Step.connecting
        run(storage.arguments("pair", endpoint), status: "Connecting to reMarkable…", receive: { [weak self] helper, data in
            guard let self, let reply = try? JSONDecoder().decode(PairingReply.self, from: data),
                  reply.hasValidPin else { helper.stop(); return }
            switch (reply.op, step) {
            case ("verify", .connecting):
                guard let code = reply.verificationCode else { helper.stop(); return }
                let peer = Peer(pin: reply.pin, host: host)
                step = .comparing
                scheduleTimeout(after: 120)
                status = "Compare the pairing codes"
                dialogs.showCode(code) { [weak self, weak helper] approved in
                    guard let self, let helper, self.operation === helper, !self.cancelled else { return }
                    guard approved else { cancel(); return }
                    let updated = peers.filter { $0.pin != peer.pin } + [peer]
                    do {
                        let staged = try storage.prepare(updated)
                        guard helper.send(Data("{\"op\":\"confirm\"}".utf8)) else { helper.stop(); return }
                        step = .confirmed(peer, updated, staged)
                        status = "Waiting for tablet approval…"
                    } catch {
                        step = .storageFailed
                        helper.stop()
                    }
                }
            case ("paired", .confirmed(let peer, let updated, let staged)) where peer.pin == reply.pin:
                // A later cancellation or sleep while the helper exits should
                // not discard a pairing that both sides have already approved.
                do {
                    try staged.commit()
                    step = .saved
                    didPair(peer, updated)
                } catch {
                    step = .storageFailed
                    helper.stop()
                }
            default:
                helper.stop()
            }
        }, finish: { [weak self] _ in
            switch step {
            case .saved: break
            case .storageFailed:
                self?.dialogs.notice("Couldn’t save pairing", "Check access to Application Support and try pairing again.")
            default:
                self?.dialogs.notice("Pairing didn’t finish", "Reopen PC sync → Pair PC on the tablet and check the address and codes. If the tablet already shows a paired computer, use Forget before retrying.")
            }
        })
    }

    func unpair(_ peer: Peer, via endpoint: Endpoint, didUnpair: @escaping () -> Void) {
        let arguments = storage.arguments("unpair", endpoint, pin: peer.pin)
        run(arguments, status: "Unpairing reMarkable…") { [weak self] succeeded in
            if succeeded {
                didUnpair()
            } else {
                self?.dialogs.notice("Couldn’t revoke pairing", "Reconnect through the LAN or Tailscale and try again. You can also forget this Mac from the tablet’s PC sync panel.")
            }
        }
    }

    func cancel() {
        guard let operation else { return }
        cancelled = true
        timeout?.invalidate()
        dialogs.closeVerification()
        operation.stop()
    }

    func stop() {
        operation?.received = nil
        operation?.closed = nil
        cancel()
        operation = nil
        timeout = nil
        status = nil
        dialogs.dismissModal()
    }

    private func scheduleTimeout(after seconds: TimeInterval) {
        timeout?.invalidate()
        let timer = Timer(timeInterval: seconds, repeats: false) { [weak self] _ in
            self?.dialogs.closeVerification()
            self?.operation?.stop()
        }
        timeout = timer
        RunLoop.main.add(timer, forMode: .common)
    }

    private func run(_ arguments: [String], status: String,
                     receive: @escaping (Channel, Data) -> Void = { _, _ in },
                     finish: @escaping (Bool) -> Void) {
        guard operation == nil else { return }
        let helper = Channel(limit: 4096)
        operation = helper
        self.status = status
        cancelled = false
        helper.received = { [weak self, weak helper] data in
            guard let self, let helper, self.operation === helper, !self.cancelled else { return }
            receive(helper, data)
        }
        helper.closed = { [weak self, weak helper] in
            guard let self, let helper, self.operation === helper else { return }
            self.operation = nil
            self.timeout?.invalidate()
            self.timeout = nil
            self.dialogs.closeVerification()
            if !self.cancelled { finish(helper.succeeded) }
            self.status = nil
        }
        do {
            try helper.start(arguments)
            scheduleTimeout(after: 15)
        } catch {
            operation = nil
            let app = Bundle.main.bundleURL.lastPathComponent
            dialogs.notice("Clipboard helper unavailable", "Open the complete \(app) bundle and try again.")
            self.status = nil
        }
    }
}
