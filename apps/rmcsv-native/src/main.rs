#![cfg_attr(windows, windows_subsystem = "windows")]

mod clipboard;
mod handwriting;
use rmcsv_core::{documents, protocol};
mod screen;
mod session;
mod ui;
mod workspace;

use gpui::{prelude::*, *};
use session::Session;
use workspace::Workspace;

actions!(
    rmcsv,
    [
        Quit,
        NewWindow,
        Close,
        Import,
        NewFolder,
        QuickOpen,
        FindHandwriting,
        Search,
        GoToPage,
        BookmarkPage,
        DuplicatePages,
        Refresh,
        Export,
        Back,
        Forward,
        Trash,
        SelectAll,
        Settings,
        OpenClipboard,
        CopyPage,
        CopySnapshot,
        Share,
        FullScreen,
        ZoomIn,
        ZoomOut,
        Fit,
        Undo,
        Redo
    ]
);

fn menus(cx: &mut App) {
    cx.on_action(|_: &NewWindow, cx| cx.defer(|cx| show_workspace(WindowRequest::New, cx)));
    cx.on_action(|_: &OpenClipboard, cx| {
        cx.defer(|cx| show_workspace(WindowRequest::Clipboard, cx))
    });
    cx.on_action(|_: &Settings, cx| cx.defer(|cx| show_workspace(WindowRequest::Settings, cx)));
    cx.on_action(|_: &Share, cx| cx.defer(show_share));
    #[cfg(windows)]
    cx.bind_keys([
        KeyBinding::new("alt-left", Back, Some("Workspace && !TextInput")),
        KeyBinding::new("alt-right", Forward, Some("Workspace && !TextInput")),
        KeyBinding::new("delete", Trash, Some("Workspace && !TextInput")),
        KeyBinding::new("ctrl-y", Redo, Some("Workspace && !TextInput")),
        KeyBinding::new("f11", FullScreen, None),
    ]);
    #[cfg(target_os = "macos")]
    cx.bind_keys([
        KeyBinding::new("cmd-[", Back, None),
        KeyBinding::new("cmd-]", Forward, None),
        KeyBinding::new("cmd-backspace", Trash, Some("Workspace && !TextInput")),
        KeyBinding::new("ctrl-cmd-f", FullScreen, None),
    ]);
    cx.bind_keys([
        KeyBinding::new("secondary-q", Quit, None),
        KeyBinding::new("secondary-w", Close, None),
        KeyBinding::new("secondary-n", NewWindow, None),
        KeyBinding::new("secondary-,", Settings, None),
        KeyBinding::new("secondary-k", QuickOpen, Some("Workspace")),
        KeyBinding::new("secondary-f", Search, None),
        KeyBinding::new("secondary-shift-f", FindHandwriting, Some("Workspace")),
        KeyBinding::new("secondary-d", BookmarkPage, Some("Reader && !TextInput")),
        KeyBinding::new(
            "secondary-d",
            DuplicatePages,
            Some("PDFTools && !TextInput"),
        ),
        KeyBinding::new("secondary-g", GoToPage, Some("Workspace && !TextInput")),
        KeyBinding::new("secondary-o", Import, None),
        KeyBinding::new("secondary-e", Export, None),
        KeyBinding::new(
            "secondary-shift-c",
            CopyPage,
            Some("Workspace && !TextInput"),
        ),
        KeyBinding::new("secondary-shift-c", CopySnapshot, Some("ScreenShare")),
        KeyBinding::new("secondary-shift-n", NewFolder, None),
        KeyBinding::new("secondary-r", Refresh, None),
        KeyBinding::new("secondary-a", SelectAll, Some("Workspace")),
        KeyBinding::new("secondary-=", ZoomIn, None),
        KeyBinding::new("secondary-+", ZoomIn, None),
        KeyBinding::new("secondary--", ZoomOut, None),
        KeyBinding::new("secondary-0", Fit, None),
        KeyBinding::new("secondary-z", Undo, Some("Workspace && !TextInput")),
        KeyBinding::new("secondary-shift-z", Redo, Some("Workspace && !TextInput")),
    ]);
    let go = workspace::go_menu(cx);
    cx.set_menus([
        Menu::new("rmcsv").items([
            MenuItem::action("Settings…", Settings),
            MenuItem::separator(),
            MenuItem::action("Quit rmcsv", Quit),
        ]),
        Menu::new("File").items([
            MenuItem::action("New Window", NewWindow),
            MenuItem::action("Quick Open…", QuickOpen),
            MenuItem::action("Import…", Import),
            MenuItem::action("New Folder…", NewFolder),
            MenuItem::action("Export…", Export),
            MenuItem::separator(),
            MenuItem::action("Universal Clipboard…", OpenClipboard),
            MenuItem::action("Screen Share", Share),
            MenuItem::action("Close Window", Close),
        ]),
        Menu::new("Edit").items([
            MenuItem::action("Undo", Undo),
            MenuItem::action("Redo", Redo),
            MenuItem::separator(),
            MenuItem::os_action("Cut", ui::field::Cut, OsAction::Cut),
            MenuItem::os_action("Copy", ui::field::Copy, OsAction::Copy),
            MenuItem::action("Copy Page as PNG", CopyPage),
            MenuItem::action("Copy Snapshot as PNG", CopySnapshot),
            MenuItem::action("Duplicate Selected Pages", DuplicatePages),
            MenuItem::os_action("Paste", ui::field::Paste, OsAction::Paste),
            MenuItem::os_action("Select All", SelectAll, OsAction::SelectAll),
            MenuItem::action("Find", Search),
            MenuItem::action("Find Handwriting…", FindHandwriting),
            MenuItem::action("Move to Trash", Trash),
        ]),
        Menu::new("View").items([
            MenuItem::action("Refresh", Refresh),
            MenuItem::separator(),
            MenuItem::action("Zoom In", ZoomIn),
            MenuItem::action("Zoom Out", ZoomOut),
            MenuItem::action("Fit Page", Fit),
            MenuItem::action("Toggle Page Bookmark", BookmarkPage),
            MenuItem::action("Toggle Full Screen", FullScreen),
        ]),
        go,
    ]);
}

fn open_window(
    session: Entity<Session>,
    document: Option<String>,
    cx: &mut App,
) -> anyhow::Result<WindowHandle<Workspace>> {
    // Let GPUI cascade windows at the current library's size on its display.
    // Full-screen and presentation windows should not dictate the new size.
    let mut display_id = None;
    let mut cascade = false;
    if let Some(active) = cx.active_window().and_then(|w| w.downcast::<Workspace>()) {
        let _ = active.update(cx, |_, w, cx| {
            if let Some(display) = w.display(cx) {
                display_id = Some(display.id());
                if let WindowBounds::Windowed(bounds) = w.window_bounds() {
                    cascade = bounds.is_contained_within(&display.visible_bounds());
                }
            }
        });
    }
    let window_bounds = (!cascade).then(|| {
        WindowBounds::Windowed(Bounds::centered(display_id, size(px(1080.), px(740.)), cx))
    });
    let owner = session.clone();
    let window = cx.open_window(
        WindowOptions {
            window_bounds,
            display_id,
            titlebar: Some(TitlebarOptions {
                title: Some("rmcsv".into()),
                appears_transparent: true,
                traffic_light_position: cfg!(target_os = "macos").then(|| point(px(14.), px(13.))),
            }),
            app_owns_titlebar_drag: true,
            window_min_size: Some(size(px(720.), px(480.))),
            ..Default::default()
        },
        move |window, cx| cx.new(|cx| Workspace::new(session, document, window, cx)),
    )?;
    owner.update(cx, |session, cx| session.resume_library(cx));
    Ok(window)
}

enum WindowRequest {
    Reopen,
    New,
    Clipboard,
    Settings,
}

// Reopen requests can come from the Dock or status menu when no GPUI
// window exists. Resolve them through the app, independent of keyboard focus.
struct Desktop(Entity<Session>);
impl Global for Desktop {}

// GPUI's Windows backend releases DirectX and its display-refresh thread
// while the tray is the only UI. Both mode switches complete synchronously.
#[cfg(windows)]
fn restore_windows(cx: &mut App) -> bool {
    if cx.graphical_environment().is_some() {
        return true;
    }
    let switch = cx.request_windowing(WindowingRequest::Windowed(GraphicalEnvironment::detect()));
    cx.foreground_executor().block_on(switch).is_ok()
}

fn show_share(cx: &mut App) {
    #[cfg(windows)]
    if !restore_windows(cx) {
        return;
    }
    if let Some(Desktop(session)) = cx.try_global::<Desktop>()
        && session.read(cx).library().is_some()
    {
        let session = session.clone();
        cx.activate(true);
        session.update(cx, |s, cx| s.share(cx));
    } else {
        show_workspace(WindowRequest::Reopen, cx);
    }
}

fn show_workspace(request: WindowRequest, cx: &mut App) {
    #[cfg(windows)]
    if !restore_windows(cx) {
        return;
    }
    let Some(Desktop(session)) = cx.try_global::<Desktop>() else {
        return;
    };
    let session = session.clone();
    let existing = cx
        .window_stack()
        .unwrap_or_default()
        .into_iter()
        .chain(cx.windows())
        .find_map(|w| w.downcast::<Workspace>());
    let reuse = !matches!(request, WindowRequest::New) || session.read(cx).library().is_none();
    let window = match existing.filter(|w| reuse && w.read(cx).is_ok()) {
        Some(window) => window,
        None => match open_window(session.clone(), None, cx) {
            Ok(window) => window,
            Err(error) => {
                session.update(cx, |s, cx| {
                    s.error = Some(error.to_string());
                    cx.notify();
                });
                return;
            }
        },
    };
    // An already-active app can recreate its last window without a new
    // activation event. Resume polling here too, using the same throttle.
    session.update(cx, |s, cx| s.refresh(true, cx));
    cx.activate(true);
    let _ = window.update(cx, |s, w, cx| {
        w.activate_window();
        match request {
            WindowRequest::Clipboard => s.show_clipboard(w, cx),
            WindowRequest::Settings => s.settings(w, cx),
            WindowRequest::Reopen | WindowRequest::New => {}
        }
    });
}

fn main() -> anyhow::Result<()> {
    #[cfg(target_os = "macos")]
    if std::env::args_os()
        .nth(1)
        .is_some_and(|arg| arg == "--recognize-handwriting")
    {
        return handwriting::worker();
    }
    let runtime = tokio::runtime::Builder::new_multi_thread()
        .enable_all()
        .worker_threads(3)
        .build()?;
    let handle = runtime.handle().clone();
    let dir = dirs::data_local_dir()
        .ok_or_else(|| anyhow::anyhow!("No local application data directory"))?
        .join("rmcsv");
    let app = gpui_platform::application()
        .with_quit_mode(QuitMode::Explicit)
        .with_assets(ui::Icons);
    app.on_reopen(|cx| show_workspace(WindowRequest::Reopen, cx));
    app.run(move |cx: &mut App| {
        ui::field::init(cx);
        menus(cx);
        let session = cx.new(|cx| Session::new(handle, dir, cx));
        cx.set_global(Desktop(session.clone()));
        clipboard::start(&session, cx);
        Workspace::bind_quit(&session, cx);
        if let Err(error) = open_window(session, None, cx) {
            eprintln!("Could not open rmcsv. {error}");
            cx.quit();
        } else {
            cx.activate(true)
        }
    });
    runtime.shutdown_background();
    Ok(())
}
