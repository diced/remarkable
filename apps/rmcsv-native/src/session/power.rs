//! Power events are hints. Re-read the OS state on the GPUI thread so a
//! queued event can never start work using stale AC status.
use super::Session;
use gpui::{Context, Task};
use tokio::sync::Notify;

#[derive(Clone, Copy, PartialEq)]
pub(super) enum Source {
    External,
    Battery,
    Saver,
    Unknown,
}

// There is one shared session. No pointer into its lifetime crosses FFI.
static CHANGED: Notify = Notify::const_new();

pub(super) struct Monitor {
    registration: platform::Registration,
    _listener: Task<()>,
}

impl Monitor {
    pub fn new(cx: &mut Context<Session>) -> Self {
        let registration = platform::Registration::new();
        let listener = cx.spawn(async move |session, cx| {
            loop {
                CHANGED.notified().await;
                if session
                    .update(cx, |s, cx| s.index_power_changed(cx))
                    .is_err()
                {
                    break;
                }
            }
        });
        Self {
            registration,
            _listener: listener,
        }
    }

    pub fn source(&self) -> Source {
        self.registration.source()
    }
}

#[cfg(target_os = "macos")]
mod platform {
    use super::{CHANGED, Source};

    unsafe extern "C" {
        fn rmcsv_index_power_watch(callback: Option<extern "C" fn()>);
        fn rmcsv_index_power_state() -> i32;
    }

    extern "C" fn changed() {
        CHANGED.notify_one();
    }

    pub(super) struct Registration;

    impl Registration {
        pub fn new() -> Self {
            // SAFETY: Session lives on the main thread, callback is static.
            unsafe { rmcsv_index_power_watch(Some(changed)) };
            Self
        }

        pub fn source(&self) -> Source {
            // SAFETY: Swift performs a synchronous read on the main thread.
            match unsafe { rmcsv_index_power_state() } {
                1 => Source::External,
                0 => Source::Battery,
                2 => Source::Saver,
                _ => Source::Unknown,
            }
        }
    }

    impl Drop for Registration {
        fn drop(&mut self) {
            // SAFETY: Uninstall this session's observer on the main thread.
            unsafe { rmcsv_index_power_watch(None) };
        }
    }
}

#[cfg(windows)]
mod platform {
    use super::{CHANGED, Source};
    use std::{ffi::c_void, ptr};
    use windows_sys::Win32::{
        System::{
            Power::{
                DEVICE_NOTIFY_SUBSCRIBE_PARAMETERS, GetSystemPowerStatus, HPOWERNOTIFY,
                PowerSettingRegisterNotification, PowerSettingUnregisterNotification,
                SYSTEM_POWER_STATUS,
            },
            SystemServices::{GUID_ACDC_POWER_SOURCE, GUID_POWER_SAVING_STATUS},
        },
        UI::WindowsAndMessaging::DEVICE_NOTIFY_CALLBACK,
    };

    unsafe extern "system" fn changed(_: *const c_void, _: u32, _: *const c_void) -> u32 {
        CHANGED.notify_one();
        0
    }

    pub(super) struct Registration {
        ac: Option<HPOWERNOTIFY>,
        saver: Option<HPOWERNOTIFY>,
        _params: Box<DEVICE_NOTIFY_SUBSCRIBE_PARAMETERS>,
    }

    impl Registration {
        pub fn new() -> Self {
            let mut params = Box::new(DEVICE_NOTIFY_SUBSCRIBE_PARAMETERS {
                Callback: Some(changed),
                Context: ptr::null_mut(),
            });
            let mut subscribe = |setting| {
                let mut handle = ptr::null_mut();
                // SAFETY: The boxed parameters outlive both subscriptions.
                // The callback has no context and never touches a GPUI object.
                let error = unsafe {
                    PowerSettingRegisterNotification(
                        &setting,
                        DEVICE_NOTIFY_CALLBACK,
                        (&raw mut *params).cast(),
                        &mut handle,
                    )
                };
                (error == 0).then_some(handle as HPOWERNOTIFY)
            };
            Self {
                ac: subscribe(GUID_ACDC_POWER_SOURCE),
                saver: subscribe(GUID_POWER_SAVING_STATUS),
                _params: params,
            }
        }

        pub fn source(&self) -> Source {
            let mut status = SYSTEM_POWER_STATUS::default();
            // SAFETY: status points to writable storage of the requested type.
            if unsafe { GetSystemPowerStatus(&mut status) } == 0 {
                return Source::Unknown;
            }
            if status.SystemStatusFlag == 1 {
                return Source::Saver;
            }
            // Don't rely on a point-in-time AC reading if unplugging
            // won't wake the scheduler. Saver status is still useful.
            if self.ac.is_none() {
                return Source::Unknown;
            }
            match status.ACLineStatus {
                1 => Source::External,
                0 => Source::Battery,
                _ => Source::Unknown,
            }
        }
    }

    impl Drop for Registration {
        fn drop(&mut self) {
            for handle in [self.ac, self.saver].into_iter().flatten() {
                // SAFETY: Each successful registration is unregistered once.
                unsafe { PowerSettingUnregisterNotification(handle) };
            }
        }
    }
}
