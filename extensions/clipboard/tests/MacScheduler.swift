import AppKit

// Exercise the shipping menu delegate with disposable defaults, keys and pasteboard.
@main struct MacScheduler {
    static func main() throws {
        let args = CommandLine.arguments
        guard args.count == 5, let port = Int(args[3]) else { exit(2) }
        let app = NSApplication.shared
        let service = Pairings(directory: URL(fileURLWithPath: args[1]))
        let peer = Peer(pin: args[4], host: args[2], manualHost: args[2])
        try service.save([peer])
        let name = "org.rmuc.test." + UUID().uuidString
        let defaults = UserDefaults(suiteName: name)!
        let pb = NSPasteboard.withUniqueName()
        defer { pb.releaseGlobally(); defaults.removePersistentDomain(forName: name) }
        let bridge = PasteboardBridge(pb, sourceApp: { nil })
        let delegate = AppDelegate(storage: service, discovery: Discovery(fallbackPort: port), board: bridge, defaults: defaults)
        delegate.applicationDidFinishLaunching(Notification(name: NSApplication.didFinishLaunchingNotification, object: app))
        defer { delegate.applicationWillTerminate(Notification(name: NSApplication.willTerminateNotification, object: app)) }

        func menu() -> NSMenu {
            let menu = NSMenu()
            delegate.menuNeedsUpdate(menu)
            return menu
        }
        func click(_ item: NSMenuItem?) {
            guard let item, item.isEnabled, let action = item.action else { fatalError("Unavailable menu action") }
            app.sendAction(action, to: item.target, from: item)
        }
        func waitFor(_ purpose: String, _ seconds: TimeInterval, _ condition: () -> Bool) {
            let limit = Date().addingTimeInterval(seconds)
            while !condition() {
                if Date() >= limit { fputs("Timed out: " + purpose + "\n", stderr); exit(3) }
                RunLoop.main.run(until: Date().addingTimeInterval(0.1))
            }
        }
        func report(_ stage: String) { print(stage); fflush(stdout) }
        waitFor("initial connection", 15) { menu().item(withTitle: "Automatic Sync")?.isEnabled == true }
        if menu().item(withTitle: "Pause Synchronization")?.state == .on {
            click(menu().item(withTitle: "Pause Synchronization"))
        }
        waitFor("unpause", 5) { menu().item(withTitle: "Send to reMarkable")?.isEnabled == true }
        let expiry = "Expire Shared Items After"
        click(menu().item(withTitle: expiry)?.submenu?.item(withTag: 15))
        waitFor("15-second expiry", 5) { menu().item(withTitle: expiry)?.submenu?.item(withTag: 15)?.state == .on }
        if menu().item(withTitle: "Automatic Sync")?.state != .on {
            click(menu().item(withTitle: "Automatic Sync"))
        }
        waitFor("automatic mode", 5) { menu().item(withTitle: "Automatic Sync")?.state == .on }
        pb.clearContents()
        pb.setString("rmuc-Qt-✓", forType: .string)
        waitFor("automatic round trip", 5) { pb.string(forType: .string) == "rmuc-field-return" && pb.string(forType: marker) != nil }
        report("STOP_FIXTURE")
        waitFor("disconnect", 6) { menu().item(withTitle: "Waiting for reMarkable") != nil }
        waitFor("private clipboard expiry during outage", 18) { pb.string(forType: marker) == nil && pb.string(forType: .string) == nil }
        report("EXPIRED")
        waitFor("Mac and tablet reconnection", 40) { menu().item(withTitle: "Connected to reMarkable") != nil }
        delegate.perform(NSSelectorFromString("sleeping"))
        delegate.perform(NSSelectorFromString("waking"))
        waitFor("wake reconnection", 15) { menu().item(withTitle: "Connected to reMarkable") != nil }
        report("PASS")
    }
}
