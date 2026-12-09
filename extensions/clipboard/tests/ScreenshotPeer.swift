import AppKit
import CryptoKit

// The live test uses the paired transport and a private AppKit pasteboard.
@main struct ScreenshotPeer {
    static func main() {
        signal(SIGPIPE, SIG_IGN)
        guard CommandLine.arguments.count == 3 else { exit(2) }
        let registry = Pairings()
        let address = CommandLine.arguments[1], pin = CommandLine.arguments[2]
        guard let profiles = try? registry.load() else { exit(3) }
        let matches = profiles.filter { peer in
            if !pin.isEmpty { return peer.pin == pin }
            return profiles.count == 1 || peer.host == address || peer.manualHost == address
        }
        guard matches.count == 1, let peer = matches.first else {
            fputs("Pair the tablet first, or select a saved tablet with --pin.\n", stderr)
            exit(3)
        }
        let host = address.isEmpty ? (peer.manualHost ?? peer.host) : address
        guard validHost(host) else { exit(2) }
        let board = NSPasteboard.withUniqueName()
        defer { board.releaseGlobally() }
        let bridge = PasteboardBridge(board, sourceApp: { nil })
        let channel = Channel()
        var done = false, ready = false, armed = false
        func event(_ value: String) { print(value); fflush(stdout) }
        channel.received = { data in
            guard let message = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any] else { return }
            switch message["op"] as? String {
            case "state":
                if !ready && message["tablet"] as? Bool == true && message["paused"] as? Bool == false {
                    ready = true
                    event("READY")
                }
            case "clear": bridge.clearOwned()
            case "item":
                guard armed, let item = try? JSONDecoder().decode(Clip.self, from: data), item.kind == "png",
                      bridge.accept(item), let bytes = board.data(forType: .png),
                      let image = NSBitmapImageRep(data: bytes),
                      let reply = try? JSONSerialization.data(withJSONObject: ["op": "ack", "id": item.id]),
                      channel.send(reply) else { return }
                armed = false
                let hash = SHA256.hash(data: bytes).map { String(format: "%02x", $0) }.joined()
                event("PNG \(image.pixelsWide) \(image.pixelsHigh) \(hash)")
            default: break
            }
        }
        channel.closed = { done = true }
        let endpoint = Endpoint(host: host, port: 48723)
        do { try channel.start(registry.arguments("sync", endpoint, pin: peer.pin)) } catch { exit(4) }
        DispatchQueue.global().async {
            while let command = readLine() {
                DispatchQueue.main.async {
                    if command == "arm" { armed = true; event("ARMED") }
                    if command == "end" { done = true }
                }
            }
        }
        while !done { RunLoop.main.run(until: Date().addingTimeInterval(0.04)) }
        channel.stop()
    }
}
