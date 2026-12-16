//! A single platform host handles clipboard sync for every window. GPUI can
//! explicitly copy a rendered page but never receives a synced payload.
use crate::{WindowRequest, session::Session};
use gpui::{App, Context, Entity, EventEmitter};
use serde::Deserialize;
use std::sync::{
    OnceLock,
    atomic::{AtomicU64, Ordering},
};
use std::{
    fs,
    io::{self, Read},
    path::PathBuf,
    time::Duration,
};
use tokio::sync::mpsc;

#[derive(Clone, Default, Deserialize, PartialEq)]
#[serde(rename_all = "camelCase")]
pub struct Snapshot {
    pub enabled: bool,
    pub menu_bar: bool,
    #[cfg(target_os = "macos")]
    #[serde(default)]
    pub notifications: Option<NotificationStatus>,
    #[cfg(windows)]
    #[serde(skip)]
    pub tray_unavailable: bool,
    pub reason: Option<String>,
    pub state: Option<State>,
}

#[cfg(target_os = "macos")]
#[derive(Clone, Copy, Deserialize, PartialEq)]
#[serde(rename_all = "lowercase")]
pub enum NotificationStatus {
    Off,
    Unrequested,
    On,
    Quiet,
    Blocked,
    Failed,
}

#[derive(Clone, Default, Deserialize, PartialEq)]
#[serde(rename_all = "camelCase")]
pub struct State {
    #[cfg(windows)]
    #[serde(skip)]
    pub prompt: Option<std::sync::Arc<Prompt>>,
    pub status: String,
    pub feedback: String,
    pub devices: Vec<String>,
    pub selected: Option<usize>,
    pub connected: bool,
    pub can_reconnect: bool,
    pub can_send: bool,
    pub busy: bool,
    pub automatic: bool,
    pub paused: bool,
    pub ttl: Option<u32>,
}

#[derive(Clone, Copy)]
pub enum Action {
    Enable,
    Disable,
    Retry,
    Reconnect,
    MenuBar(bool),
    #[cfg(target_os = "macos")]
    Notifications(bool),
    #[cfg(target_os = "macos")]
    NotificationSettings,
    #[cfg(target_os = "macos")]
    TestNotification,
    Send,
    Pause,
    Automatic,
    Lifetime(i32),
    Select(i32),
    Pair,
    Unpair,
    Address,
    Cancel,
}

#[cfg_attr(windows, path = "clipboard/windows/mod.rs")]
#[cfg_attr(target_os = "macos", path = "clipboard/macos.rs")]
mod platform;
pub(crate) use platform::Page;
#[cfg(windows)]
pub(crate) use platform::{Prompt, answer};

#[derive(Deserialize)]
#[serde(rename_all = "lowercase")]
enum MenuAction {
    Show,
    Share,
    Settings,
    Clipboard,
    Quit,
}

#[derive(Deserialize)]
#[serde(untagged)]
enum Event {
    Status(Snapshot),
    Menu(MenuAction),
}

// Keep menu requests ordered with connection status changes.
static EVENTS: OnceLock<mpsc::UnboundedSender<Event>> = OnceLock::new();

// A dormant pairing may predate protected identity storage. Read only the
// public PEM marker and never start a helper for new or already sealed stores.
fn unprotected_pairing() -> io::Result<Option<PathBuf>> {
    const MARKER: &[u8] = b"-----BEGIN CERTIFICATE-----";
    const SEALED: &[u8] = b"rmcsv/desktop-identity/v1\0";
    let mut dir = dirs::data_local_dir().ok_or(io::ErrorKind::NotFound)?;
    for name in ["rmcsv", "clipboard", "pairing"] {
        dir.push(name);
        let meta = match dir.symlink_metadata() {
            Err(e) if e.kind() == io::ErrorKind::NotFound => return Ok(None),
            other => other?,
        };
        if !meta.is_dir() || redirected(&meta) {
            return Err(io::ErrorKind::PermissionDenied.into());
        }
    }
    let path = dir.join("identity.pem");
    let info = match path.symlink_metadata() {
        Err(e) if e.kind() == io::ErrorKind::NotFound => return Ok(None),
        other => other?,
    };
    if !info.is_file() || redirected(&info) {
        return Err(io::ErrorKind::PermissionDenied.into());
    }
    let mut options = fs::File::options();
    #[cfg(windows)]
    {
        use std::os::windows::fs::OpenOptionsExt;
        options.custom_flags(windows_sys::Win32::Storage::FileSystem::FILE_FLAG_OPEN_REPARSE_POINT);
    }
    let mut file = options.read(true).open(path)?;
    let current = file.metadata()?;
    if !current.is_file() || redirected(&current) {
        return Err(io::ErrorKind::PermissionDenied.into());
    }
    #[cfg(target_os = "macos")]
    {
        use std::os::unix::fs::MetadataExt;
        if current.mode() & 0o077 != 0 || current.dev() != info.dev() || current.ino() != info.ino()
        {
            return Err(io::ErrorKind::PermissionDenied.into());
        }
    }
    let mut marker = [0; MARKER.len()];
    file.read_exact(&mut marker)?;
    if marker == MARKER {
        Ok(Some(dir))
    } else if marker.starts_with(SEALED) {
        Ok(None)
    } else {
        Err(io::ErrorKind::InvalidData.into())
    }
}

#[cfg(windows)]
fn redirected(meta: &fs::Metadata) -> bool {
    use std::os::windows::fs::MetadataExt;
    meta.file_attributes() & windows_sys::Win32::Storage::FileSystem::FILE_ATTRIBUTE_REPARSE_POINT
        != 0
}

#[cfg(target_os = "macos")]
fn redirected(meta: &fs::Metadata) -> bool {
    meta.is_symlink()
}

async fn protect_pairing() -> io::Result<()> {
    let Some(dir) = tokio::task::spawn_blocking(unprotected_pairing).await?? else {
        return Ok(());
    };
    tokio::time::timeout(Duration::from_secs(12), platform::protect(&dir)).await??;
    if tokio::task::spawn_blocking(unprotected_pairing)
        .await??
        .is_some()
    {
        return Err(io::Error::other("Clipboard identity is still unprotected."));
    }
    Ok(())
}

pub fn check_pairing(session: &Entity<Session>, cx: &mut App) {
    const WARNING: &str = "Couldn’t protect your saved pairing. Open Universal Clipboard to retry.";
    if session.read(cx).pairing_check.is_some() {
        return;
    }
    let protection = session.read(cx).runtime.spawn(protect_pairing());
    session.update(cx, |s, cx| {
        s.pairing_check = Some(protection.abort_handle());
        if s.pairing_warning {
            cx.notify();
        }
    });
    let owner = session.downgrade();
    cx.spawn(async move |cx| {
        let failed = match protection.await {
            Ok(Ok(())) => false,
            Err(error) if error.is_cancelled() => return,
            _ => true,
        };
        let _ = owner.update(cx, |s, cx| {
            s.pairing_check = None;
            if failed || s.pairing_warning {
                if failed && !s.pairing_warning {
                    s.error.get_or_insert_with(|| WARNING.to_owned());
                } else if !failed && s.error.as_deref() == Some(WARNING) {
                    s.error = None;
                }
                s.pairing_warning = failed;
                cx.notify();
            }
        });
    })
    .detach();
}

// Clipboard feedback can change several times during a single transfer.
// A reader or PDF editor has no reason to redraw for those updates.
pub struct Changed {
    pub sidebar: bool,
    pub settings: bool,
}

impl EventEmitter<Changed> for Session {}

impl Snapshot {
    fn indicator(&self) -> Option<(&str, bool, bool)> {
        self.state.as_ref().map(|state| {
            (
                state.status.as_str(),
                state.connected,
                state.connected && state.paused,
            )
        })
    }

    fn settings_changed(&self, next: &Self) -> bool {
        #[cfg(windows)]
        if self.tray_unavailable != next.tray_unavailable
            || (next.tray_unavailable && self.reason != next.reason)
        {
            return true;
        }
        self.menu_bar != next.menu_bar
    }
}

fn update_status(s: &mut Session, next: Snapshot, cx: &mut Context<Session>) {
    let old = &s.clipboard;
    if old == &next {
        return;
    }
    // A failed tray must not strand a windowless process.
    if old.menu_bar && !next.menu_bar && cx.windows().is_empty() {
        crate::Workspace::quit(s.finalizers.clone(), cx);
    }
    let changes = Changed {
        sidebar: old.indicator() != next.indicator(),
        settings: old.settings_changed(&next),
    };
    s.clipboard = next;
    cx.emit(changes);
}

pub fn start(session: &Entity<Session>, cx: &mut App) {
    let (tx, mut rx) = mpsc::unbounded_channel();
    if EVENTS.set(tx).is_err() {
        return;
    }
    check_pairing(session, cx);
    let owner = session.downgrade();
    let finalizers = session.read(cx).finalizers.clone();
    cx.spawn(async move |cx| {
        while let Some(event) = rx.recv().await {
            let next = match event {
                Event::Status(snapshot) => snapshot,
                Event::Menu(action) => {
                    cx.update(|cx| match action {
                        MenuAction::Show => crate::show_workspace(WindowRequest::Reopen, cx),
                        MenuAction::Share => crate::show_share(cx),
                        MenuAction::Settings => crate::show_workspace(WindowRequest::Settings, cx),
                        MenuAction::Clipboard => {
                            crate::show_workspace(WindowRequest::Clipboard, cx)
                        }
                        MenuAction::Quit => crate::Workspace::quit(finalizers.clone(), cx),
                    });
                    continue;
                }
            };
            if owner
                .update(cx, |s, cx| update_status(s, next, cx))
                .is_err()
            {
                break;
            }
        }
    })
    .detach();
    let mut ready = session.read(cx).library().is_some();
    platform::start(ready, &session.read(cx).runtime);
    cx.observe(session, move |session, cx| {
        let next = session.read(cx).library().is_some();
        if ready != next {
            ready = next;
            platform::set_ready(ready);
        }
    })
    .detach();
    cx.on_app_quit(|_| platform::stop()).detach();
}

impl Action {
    #[cfg(windows)]
    pub fn perform(self) {
        platform::action(self);
    }

    #[cfg(target_os = "macos")]
    pub fn perform(self) {
        let (name, value) = match self {
            Self::Enable => (c"enable", 0),
            Self::Disable => (c"disable", 0),
            Self::Retry => (c"retry", 0),
            Self::Reconnect => (c"reconnect", 0),
            Self::MenuBar(visible) => (c"menuBar", i32::from(visible)),
            #[cfg(target_os = "macos")]
            Self::Notifications(enabled) => (c"notifications", i32::from(enabled)),
            #[cfg(target_os = "macos")]
            Self::NotificationSettings => (c"notificationSettings", 0),
            #[cfg(target_os = "macos")]
            Self::TestNotification => (c"testNotification", 0),
            Self::Send => (c"send", 0),
            Self::Pause => (c"pause", 0),
            Self::Automatic => (c"automatic", 0),
            Self::Lifetime(seconds) => (c"ttl", seconds),
            Self::Select(index) => (c"select", index),
            Self::Pair => (c"pair", 0),
            Self::Unpair => (c"unpair", 0),
            Self::Address => (c"address", 0),
            Self::Cancel => (c"cancel", 0),
        };
        platform::action(name, value);
    }
}

// Two windows may render from the same pasteboard version. Honor the
// most recent copy request regardless of which page renders first.
static COPY_TICKET: AtomicU64 = AtomicU64::new(0);

pub struct PageCopy {
    version: platform::Version,
    ticket: u64,
}

impl PageCopy {
    pub fn begin() -> Self {
        Self {
            version: platform::version(),
            ticket: COPY_TICKET.fetch_add(1, Ordering::Relaxed).wrapping_add(1),
        }
    }

    pub fn check(&self) -> anyhow::Result<()> {
        anyhow::ensure!(
            self.ticket == COPY_TICKET.load(Ordering::Relaxed),
            "A newer copy request took priority."
        );
        Ok(())
    }

    pub fn finish(self, page: Page) -> anyhow::Result<()> {
        self.check()?;
        platform::copy_page(self.version, page).map_err(anyhow::Error::msg)
    }
}
