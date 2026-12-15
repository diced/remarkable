import Foundation
import IOKit.ps
import notify

// GPUI installs and removes one listener on the main thread. The callback
// holds no app state and only wakes the Rust session to sample current power.
public typealias IndexPowerCallback = @convention(c) () -> Void

private final class PowerObserver {
    private var token: Int32 = 0
    private var saver: NSObjectProtocol?

    init?(_ changed: @escaping IndexPowerCallback) {
        guard notify_register_dispatch(kIOPSNotifyPowerSource, &token, .main, { _ in changed() })
            == NOTIFY_STATUS_OK else { return nil }
        saver = NotificationCenter.default.addObserver(
            forName: .NSProcessInfoPowerStateDidChange, object: nil, queue: .main
        ) { _ in changed() }
    }

    deinit {
        if let saver {
            NotificationCenter.default.removeObserver(saver)
            notify_cancel(token)
        }
    }
}

private var observer: PowerObserver?

@_cdecl("rmcsv_index_power_watch")
public func watchIndexPower(_ callback: IndexPowerCallback?) {
    observer = callback.flatMap(PowerObserver.init)
}

@_cdecl("rmcsv_index_power_state")
public func indexPowerState() -> Int32 {
    guard observer != nil else { return -1 }
    if ProcessInfo.processInfo.isLowPowerModeEnabled { return 2 }
    // A full laptop battery may be on AC without actively charging.
    return IOPSGetTimeRemainingEstimate() == kIOPSTimeRemainingUnlimited ? 1 : 0
}
