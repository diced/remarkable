import Foundation

struct TabletState: Decodable, Equatable {
    let auto: Bool, paused: Bool, paired: Bool, tablet: Bool
    let ttl: Int
}

// Preferences belong to the selected tablet. A pending opt-out survives
// a disconnect. Enabling automatic sync requires a live confirmation.
struct ClipboardPolicy {
    private let defaults: UserDefaults
    private(set) var activeID: String?
    private(set) var state: TabletState?
    private var lastPaused = false
    private var enablingAuto = false

    init(defaults: UserDefaults) {
        self.defaults = defaults
        activeID = defaults.string(forKey: "clipboard.selectedDevice")
    }

    private enum Key: String {
        case pauseIntent, disableAuto, automatic
    }

    private subscript(key: Key) -> Bool? {
        get {
            guard let activeID else { return nil }
            return defaults.object(forKey: "clipboard.\(key.rawValue).\(activeID)") as? Bool
        }
        set {
            guard let activeID else { return }
            defaults.set(newValue, forKey: "clipboard.\(key.rawValue).\(activeID)")
        }
    }

    var pendingPause: Bool? { self[.pauseIntent] }
    var paused: Bool { pendingPause ?? state?.paused ?? lastPaused }
    var ready: Bool { state?.paired == true && state?.paused == false && !paused }

    private var disablingAuto: Bool { self[.disableAuto] == true }
    var automatic: Bool {
        state?.auto == true && !enablingAuto && !disablingAuto && self[.automatic] == true
    }
    var automaticSelection: Bool { enablingAuto || automatic }

    mutating func disconnect() {
        if let state { lastPaused = state.paused }
        enablingAuto = false
        state = nil
    }

    mutating func select(_ id: String?, freshPairing: Bool = false) {
        disconnect()
        lastPaused = false
        activeID = id
        defaults.set(id, forKey: "clipboard.selectedDevice")
        if freshPairing { self[.automatic] = nil }
    }

    mutating func forget(selecting next: String?) {
        self[.pauseIntent] = nil
        self[.disableAuto] = nil
        self[.automatic] = nil
        select(next)
    }

    mutating func togglePause() -> Bool {
        let value = !paused
        self[.pauseIntent] = value
        return value
    }

    // The tablet does not acknowledge a no-op. Consent can be granted
    // locally if the tablet has already enabled automatic sharing.
    mutating func toggleAutomatic() -> Bool? {
        guard let state else { return nil }
        let enable = !automaticSelection
        let needsChange = enablingAuto || disablingAuto || state.auto != enable
        enablingAuto = enable && needsChange
        self[.automatic] = enable && !needsChange ? true : nil
        self[.disableAuto] = enable ? nil : true
        return needsChange ? enable : nil
    }

    func needsUpdate(_ next: TabletState) -> Bool {
        state != next || pendingPause != nil || enablingAuto || disablingAuto
    }

    // Both settings can be confirmed or retried by a single state message.
    mutating func apply(_ next: TabletState) -> [String: Any]? {
        state = next
        var retry: [String: Any] = [:]
        if let pendingPause {
            if pendingPause == next.paused { self[.pauseIntent] = nil }
            else { retry["paused"] = pendingPause }
        }
        if enablingAuto && next.auto {
            enablingAuto = false
            self[.automatic] = true
        }
        if disablingAuto {
            if next.auto { retry["auto"] = false }
            else { self[.disableAuto] = nil }
        }
        guard !retry.isEmpty else { return nil }
        retry["op"] = "settings"
        return retry
    }
}
