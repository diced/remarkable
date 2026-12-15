import AppKit

// Exercise the rmcsv clipboard controller with disposable defaults, keys and pasteboard.
@main struct MacScheduler {
    static func main() throws {
        let args = CommandLine.arguments
        guard args.count == 5, let port = Int(args[3]) else { exit(2) }
        signal(SIGPIPE, SIG_IGN)
        _ = NSApplication.shared
        let service = Pairings(directory: URL(fileURLWithPath: args[1]))
        let peer = Peer(pin: args[4], host: args[2], manualHost: args[2])
        try service.save([peer])
        let name = "rmcsv.clipboard.test." + UUID().uuidString
        let defaults = UserDefaults(suiteName: name)!
        let pb = NSPasteboard.withUniqueName()
        defer { pb.releaseGlobally(); defaults.removePersistentDomain(forName: name) }
        let bridge = PasteboardBridge(pb, sourceApp: { nil })
        let controller = ClipboardController(storage: service, discovery: Discovery(fallbackPort: port),
                                             board: bridge, defaults: defaults)
        try controller.start {}
        defer { controller.stop() }
        var state: ClipboardStatus { controller.clipboardStatus }

        func waitFor(_ purpose: String, _ seconds: TimeInterval, _ condition: () -> Bool) {
            let limit = Date().addingTimeInterval(seconds)
            while !condition() {
                if Date() >= limit { fputs("Timed out: " + purpose + "\n", stderr); exit(3) }
                RunLoop.main.run(until: Date().addingTimeInterval(0.1))
            }
        }
        func report(_ stage: String) { print(stage); fflush(stdout) }
        waitFor("initial connection", 15) { state.connected }
        if state.paused { controller.perform("pause") }
        waitFor("unpause", 5) { state.canSend }
        controller.perform("ttl", value: 15)
        waitFor("15-second expiry", 5) { state.ttl == 15 }
        if !state.automatic { controller.perform("automatic") }
        waitFor("automatic mode", 5) { state.automatic }
        pb.clearContents()
        pb.setString("rmuc-Qt-✓", forType: .string)
        waitFor("automatic round trip", 5) { pb.string(forType: .string) == "rmuc-field-return" && pb.string(forType: marker) != nil }
        report("STOP_FIXTURE")
        waitFor("disconnect", 6) { !state.connected }
        waitFor("private clipboard expiry during outage", 18) { pb.string(forType: marker) == nil && pb.string(forType: .string) == nil }
        report("EXPIRED")
        waitFor("Mac and tablet reconnection", 40) { state.tabletReady }
        NSWorkspace.shared.notificationCenter.post(name: NSWorkspace.willSleepNotification, object: nil)
        NSWorkspace.shared.notificationCenter.post(name: NSWorkspace.didWakeNotification, object: nil)
        waitFor("wake reconnection", 15) { state.tabletReady }
        report("PASS")
    }
}
