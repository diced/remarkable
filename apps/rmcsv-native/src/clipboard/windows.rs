//! Only commands and presentation state pass through the helper pipes.
//! The helper owns the clipboard listener, pairing dialogs and tray icon.
use super::{EVENTS, Event, Snapshot};
use serde_json::{Value, json};
use std::{
    ffi::CStr,
    io,
    os::windows::io::{AsRawHandle, FromRawHandle, OwnedHandle},
    process::Stdio,
    ptr,
    sync::OnceLock,
    time::Duration,
};
use tokio::{
    io::{AsyncBufReadExt, AsyncWriteExt, BufReader, Lines},
    process::{Child, ChildStdout, Command},
    sync::{mpsc, oneshot},
};
use windows_registry::CURRENT_USER;
use windows_sys::Win32::System::JobObjects::*;

#[path = "windows_page.rs"]
mod page;
pub(super) type Version = u32;
pub(crate) use page::Page;
pub(super) use page::{copy_page, version};

const SETTINGS: &str = r"Software\rmcsv";
static COMMANDS: OnceLock<mpsc::UnboundedSender<Request>> = OnceLock::new();

enum Request {
    Ready(bool),
    Action(&'static str, i32, u32),
    Stop(oneshot::Sender<()>),
}

pub(super) fn start(ready: bool, runtime: &tokio::runtime::Handle) {
    let (tx, rx) = mpsc::unbounded_channel();
    if COMMANDS.set(tx).is_ok() {
        runtime.spawn(run(rx, ready));
    }
}

pub(super) fn set_ready(ready: bool) {
    post(Request::Ready(ready));
}

pub(super) fn action(name: &'static CStr, value: i32) {
    let name = name.to_str().expect("static ASCII command");
    let sequence = if name == "send" { version() } else { 0 };
    post(Request::Action(name, value, sequence))
}

fn post(request: Request) {
    if let Some(tx) = COMMANDS.get() {
        let _ = tx.send(request);
    }
}

pub(super) fn stop() -> impl Future<Output = ()> {
    let (tx, rx) = oneshot::channel();
    post(Request::Stop(tx));
    async move {
        let _ = rx.await;
    }
}

// Close the complete helper tree even on parent process failure. Attach
// before the first configuration, which is what starts the network client.
fn own_process(child: &Child) -> io::Result<OwnedHandle> {
    let handle = child.raw_handle().ok_or(io::ErrorKind::BrokenPipe)?;
    // SAFETY: the job is unnamed, uniquely owned, and gets no inheritable
    // handle. The child stays alive throughout the assignment.
    unsafe {
        let raw = CreateJobObjectW(ptr::null(), ptr::null());
        if raw.is_null() {
            return Err(io::Error::last_os_error());
        }
        let job = OwnedHandle::from_raw_handle(raw);
        let mut limits = JOBOBJECT_EXTENDED_LIMIT_INFORMATION::default();
        limits.BasicLimitInformation.LimitFlags = JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE;
        if SetInformationJobObject(
            job.as_raw_handle(),
            JobObjectExtendedLimitInformation,
            (&raw const limits).cast(),
            size_of_val(&limits) as u32,
        ) == 0
            || AssignProcessToJobObject(job.as_raw_handle(), handle) == 0
        {
            return Err(io::Error::last_os_error());
        }
        Ok(job)
    }
}

struct Helper {
    child: Child,
    lines: Lines<BufReader<ChildStdout>>,
    _job: OwnedHandle,
}

impl Helper {
    fn launch(args: &[&str]) -> io::Result<Self> {
        let path = std::env::current_exe()?.with_file_name("rmcsv-clipboard.exe");
        let mut child = Command::new(path)
            .args(args)
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::null())
            .kill_on_drop(true)
            .spawn()?;
        let job = own_process(&child)?;
        let lines = BufReader::new(child.stdout.take().expect("piped stdout")).lines();
        Ok(Self {
            child,
            lines,
            _job: job,
        })
    }

    async fn send(&mut self, command: Value) -> io::Result<()> {
        let input = self.child.stdin.as_mut().ok_or(io::ErrorKind::BrokenPipe)?;
        let mut frame = serde_json::to_vec(&command)?;
        frame.push(b'\n');
        tokio::time::timeout(Duration::from_secs(1), input.write_all(&frame)).await?
    }

    async fn close(mut self) {
        // EOF lets WinForms remove its icon and clear only owned items.
        drop(self.child.stdin.take());
        let _ = tokio::time::timeout(Duration::from_millis(500), self.child.wait()).await;
    }
}

pub(super) async fn protect(_: &std::path::Path) -> io::Result<()> {
    let mut helper = Helper::launch(&["--protect"])?;
    // The embedded transport may start only after the host belongs to our job.
    let input = helper
        .child
        .stdin
        .as_mut()
        .ok_or(io::ErrorKind::BrokenPipe)?;
    input.write_all(&[1]).await?;
    if !helper.child.wait().await?.success() {
        return Err(io::Error::other("Could not protect clipboard pairing."));
    }
    Ok(())
}

struct Preferences {
    enabled: bool,
    menu: bool,
    ready: bool,
}

impl Preferences {
    fn load(ready: bool) -> Self {
        let key = CURRENT_USER.open(SETTINGS).ok();
        let flag = |name| key.as_ref().and_then(|k| k.get_u32(name).ok()) == Some(1);
        Self {
            enabled: flag("Clipboard"),
            menu: flag("Tray"),
            ready,
        }
    }

    fn configuration(&self) -> Value {
        json!({"action": "configure", "enabled": self.enabled, "menuBar": self.menu, "ready": self.ready})
    }

    fn unavailable(&self) {
        let reason = (self.enabled || self.menu).then(|| {
            "Couldn’t start the Windows clipboard helper. Keep both executables together and install .NET 10 Desktop Runtime.".to_owned()
        });
        // Never keep a session alive on the promise of a missing tray.
        publish(Event::Status(Snapshot {
            enabled: self.enabled,
            tray_unavailable: self.menu,
            reason,
            ..Default::default()
        }));
    }
}

fn publish(event: Event) {
    if let Some(tx) = EVENTS.get() {
        let _ = tx.send(event);
    }
}

async fn run(mut commands: mpsc::UnboundedReceiver<Request>, ready: bool) {
    let mut prefs = Preferences::load(ready);
    let mut helper = None;
    let mut pending = Some(prefs.configuration());
    loop {
        if let Some(command) = pending.take() {
            if !prefs.enabled && !prefs.menu {
                if let Some(h) = helper.take() {
                    Helper::close(h).await;
                }
                prefs.unavailable();
            } else {
                if helper.is_none() {
                    helper = Helper::launch(&[]).ok();
                }
                let Some(h) = &mut helper else {
                    prefs.unavailable();
                    continue;
                };
                if h.send(command).await.is_err() {
                    helper = None;
                    prefs.unavailable();
                }
            }
        }

        let request = tokio::select! {
            request = commands.recv() => request,
            line = async { helper.as_mut().unwrap().lines.next_line().await }, if helper.is_some() => {
                match line {
                    Ok(Some(line)) => {
                        if let Ok(event) = serde_json::from_str::<Event>(&line) {
                            publish(event);
                        }
                    }
                    _ => {
                        helper = None;
                        prefs.unavailable();
                    }
                }
                continue;
            }
        };
        match request {
            None => break,
            Some(Request::Stop(done)) => {
                if let Some(h) = helper {
                    h.close().await;
                }
                let _ = done.send(());
                break;
            }
            Some(Request::Ready(ready)) => {
                prefs.ready = ready;
                if helper.is_none() {
                    continue;
                }
            }
            Some(Request::Action(cmd @ ("enable" | "disable"), _, _)) => {
                prefs.enabled = cmd == "enable";
                let _ = CURRENT_USER
                    .create(SETTINGS)
                    .and_then(|k| k.set_u32("Clipboard", prefs.enabled.into()));
            }
            Some(Request::Action("menuBar", value, _)) => {
                prefs.menu = value != 0;
                let _ = CURRENT_USER
                    .create(SETTINGS)
                    .and_then(|k| k.set_u32("Tray", prefs.menu.into()));
            }
            Some(Request::Action("retry", _, _)) => {}
            Some(Request::Action(action, value, sequence)) => {
                if helper.is_some() {
                    pending = Some(json!({"action":action, "value":value, "version":sequence}));
                }
                continue;
            }
        }
        pending = Some(prefs.configuration());
    }
}
