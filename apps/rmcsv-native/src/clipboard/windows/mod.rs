//! One event-driven Windows host shared by all app windows. No helper processes.
mod controller;
mod formats;
mod link;
mod page;
mod pairing;
mod store;
mod transport;
mod tray;

use super::{Action, EVENTS, Event, MenuAction, Snapshot, State};
use controller::Controller;
use std::{future::pending, io, path::Path, sync::OnceLock};
use tokio::sync::{mpsc, oneshot};
use windows_registry::CURRENT_USER;

pub(super) type Version = u32;
pub(crate) use page::Page;
pub(super) use page::{copy_page, version};
pub(crate) use pairing::Prompt;

const SETTINGS: &str = r"Software\rmcsv";
static COMMANDS: OnceLock<mpsc::UnboundedSender<Request>> = OnceLock::new();

enum Request {
    Ready(bool),
    Action(Action, u32),
    Answer(u64, String),
    Changed,
    Explorer,
    Sleep(bool),
    Stop(oneshot::Sender<()>),
}

pub(super) async fn protect(dir: &Path) -> io::Result<()> {
    let dir = dir.to_owned();
    tokio::task::spawn_blocking(move || {
        let store = store::Store::load()?;
        anyhow::ensure!(store.dir == dir);
        store::identity(&dir, false)?;
        Ok::<_, anyhow::Error>(())
    })
    .await?
    .map_err(io::Error::other)
}

fn post(request: Request) {
    if let Some(tx) = COMMANDS.get() {
        let _ = tx.send(request);
    }
}

fn publish(event: Event) {
    if let Some(tx) = EVENTS.get() {
        let _ = tx.send(event);
    }
}

pub(super) fn start(ready: bool, runtime: &tokio::runtime::Handle) {
    let (tx, rx) = mpsc::unbounded_channel();
    if COMMANDS.set(tx).is_ok() {
        runtime.spawn(run(ready, rx));
    }
}
pub(super) fn set_ready(ready: bool) {
    post(Request::Ready(ready));
}
pub(super) fn action(action: Action) {
    post(Request::Action(
        action,
        if matches!(action, Action::Send) {
            version()
        } else {
            0
        },
    ));
}
pub(crate) fn answer(id: u64, text: String) {
    post(Request::Answer(id, text));
}
pub(super) fn stop() -> impl Future<Output = ()> {
    let (tx, rx) = oneshot::channel();
    post(Request::Stop(tx));
    async move {
        let _ = rx.await;
    }
}

async fn run(mut ready: bool, mut commands: mpsc::UnboundedReceiver<Request>) {
    let flag = |name: &str| {
        CURRENT_USER
            .open(SETTINGS)
            .and_then(|k| k.get_u32(name))
            .ok()
            == Some(1)
    };
    let mut enabled = flag("Clipboard");
    let mut tray = flag("Tray");
    let mut window = None;
    let mut controller = None;
    let mut configure = true;
    let mut asleep = false;
    let mut last_status = None;
    loop {
        if configure {
            configure = false;
            if !enabled {
                controller = None;
            }
            if !enabled && !tray {
                window = None;
            } else if window.is_none() {
                window = tray::Window::new();
            }
            if let Some(w) = &window
                && enabled
                && controller.is_none()
            {
                controller = Controller::new(w.hwnd, asleep).ok();
            }
        }
        let mut status = Snapshot {
            enabled,
            menu_bar: tray,
            ..Default::default()
        };
        if let Some(c) = &mut controller {
            c.tick();
            status.state = Some(c.snapshot());
        } else if enabled {
            status.reason = Some(
                "Couldn’t open the clipboard or saved devices. Check folder permissions and retry."
                    .into(),
            );
        }
        if let Some(w) = &mut window {
            let listen = controller.as_ref().is_some_and(Controller::listen);
            w.update(ready, &status, listen);
            if listen
                && !w.listening
                && let Some(s) = &mut status.state
            {
                s.status = "Clipboard listener unavailable. Turn Clipboard off and on.".into();
            }
        }
        if tray && window.as_ref().is_none_or(|w| !w.visible) {
            status.tray_unavailable = true;
            status.menu_bar = false;
            status.reason = Some("Couldn’t show the tray icon. Try again.".into());
        }
        if last_status.as_ref() != Some(&status) {
            publish(Event::Status(status.clone()));
            last_status = Some(status);
        }
        let request = tokio::select! {
            biased;
            request=commands.recv()=>request,
            _=async{match &mut controller {Some(c)=>c.next().await,None=>pending().await}}=>continue,
        };
        match request {
            Some(Request::Stop(done)) => {
                drop(controller);
                drop(window);
                let _ = done.send(());
                return;
            }
            None => return,
            Some(Request::Ready(value)) => ready = value,
            Some(Request::Explorer) => {
                if let Some(w) = &mut window {
                    w.visible = false;
                }
            }
            Some(Request::Sleep(value)) => {
                asleep = value;
                if let Some(c) = &mut controller {
                    c.sleep(value);
                }
            }
            Some(Request::Changed) => {
                if let Some(c) = &mut controller {
                    c.changed();
                }
            }
            Some(Request::Answer(id, text)) => {
                if let Some(c) = &mut controller {
                    c.answer(id, text);
                }
            }
            Some(Request::Action(action, sequence)) => {
                let setting = match action {
                    Action::Enable | Action::Disable => {
                        enabled = matches!(action, Action::Enable);
                        Some(("Clipboard", enabled))
                    }
                    Action::MenuBar(on) => {
                        tray = on;
                        Some(("Tray", on))
                    }
                    Action::Retry => {
                        configure = true;
                        None
                    }
                    other => {
                        if let Some(c) = &mut controller {
                            c.perform(other, sequence);
                        }
                        None
                    }
                };
                if let Some((name, value)) = setting {
                    let _ = CURRENT_USER
                        .create(SETTINGS)
                        .and_then(|k| k.set_u32(name, value.into()));
                    configure = true;
                }
            }
        }
    }
}
