//! The hidden window receives clipboard and power notifications. Its thread
//! sleeps in GetMessage when there is nothing to do.
use super::{Action, Event, MenuAction, Request, Snapshot, action, post, publish};
use std::{
    ptr::{null, null_mut},
    sync::{LazyLock, Mutex},
};
use windows_sys::{
    Win32::{
        Foundation::*,
        System::{DataExchange::*, LibraryLoader::GetModuleHandleW},
        UI::{Shell::*, WindowsAndMessaging::*},
    },
    core::w,
};

const CLICK: u32 = WM_APP + 1;
const EXIT: u32 = WM_APP + 2;
static RESTART: LazyLock<u32> =
    LazyLock::new(|| unsafe { RegisterWindowMessageW(w!("TaskbarCreated")) });
static MENU: Mutex<Option<(bool, Snapshot)>> = Mutex::new(None);

fn menu(hwnd: HWND) {
    let Some((ready, snapshot)) = MENU.lock().ok().and_then(|m| m.clone()) else {
        return;
    };
    // SAFETY: menu and strings are owned by this thread and the menu is
    // destroyed before dispatching. No lock spans TrackPopupMenu's nested loop.
    let choice = unsafe {
        let h = CreatePopupMenu();
        if h.is_null() {
            return;
        }
        let add = |id: usize, text: &str, enabled: bool| {
            let text: Vec<_> = text.replace('&', "&&").encode_utf16().chain([0]).collect();
            AppendMenuW(
                h,
                if enabled { MF_STRING } else { MF_GRAYED },
                id,
                text.as_ptr(),
            );
        };
        let separator = || {
            AppendMenuW(h, MF_SEPARATOR, 0, null());
        };
        add(1, "Open rmcsv", true);
        if ready {
            add(2, "Screen Share", true);
        }
        separator();
        if let Some(s) = snapshot.state.as_ref() {
            add(
                0,
                if s.feedback.is_empty() {
                    &s.status
                } else {
                    &s.feedback
                },
                false,
            );
            if s.busy {
                add(6, "Cancel", true);
            } else if s.selected.is_some() {
                if s.connected {
                    add(3, "Send clipboard", s.can_send);
                } else if s.can_reconnect {
                    add(4, "Connect now", true);
                }
                add(
                    5,
                    if s.paused {
                        "Resume sync"
                    } else {
                        "Pause sync"
                    },
                    true,
                );
            }
        }
        add(7, "Universal Clipboard…", true);
        add(8, "Settings…", true);
        separator();
        add(9, "Quit rmcsv", true);
        let mut pos = POINT::default();
        GetCursorPos(&mut pos);
        SetForegroundWindow(hwnd);
        let id = TrackPopupMenu(
            h,
            TPM_RETURNCMD | TPM_RIGHTBUTTON,
            pos.x,
            pos.y,
            0,
            hwnd,
            null(),
        );
        PostMessageW(hwnd, WM_NULL, 0, 0);
        DestroyMenu(h);
        id
    };
    match choice {
        1 => publish(Event::Menu(MenuAction::Show)),
        2 => publish(Event::Menu(MenuAction::Share)),
        3 => action(Action::Send),
        4 => action(Action::Reconnect),
        5 => action(Action::Pause),
        6 => action(Action::Cancel),
        7 => publish(Event::Menu(MenuAction::Clipboard)),
        8 => publish(Event::Menu(MenuAction::Settings)),
        9 => publish(Event::Menu(MenuAction::Quit)),
        _ => (),
    }
}

unsafe extern "system" fn window_proc(hwnd: HWND, msg: u32, w: WPARAM, l: LPARAM) -> LRESULT {
    match msg {
        WM_CLIPBOARDUPDATE => post(Request::Changed),
        WM_POWERBROADCAST => {
            match w as u32 {
                PBT_APMSUSPEND => post(Request::Sleep(true)),
                PBT_APMRESUMESUSPEND | PBT_APMRESUMEAUTOMATIC => post(Request::Sleep(false)),
                _ => (),
            }
            return 1;
        }
        CLICK => match l as u32 {
            WM_LBUTTONUP => publish(Event::Menu(MenuAction::Show)),
            WM_RBUTTONUP => menu(hwnd),
            _ => (),
        },
        EXIT => unsafe {
            DestroyWindow(hwnd);
        },
        WM_CLOSE => (),
        WM_DESTROY => unsafe { PostQuitMessage(0) },
        _ if msg != 0 && msg == *RESTART => post(Request::Explorer),
        _ => return unsafe { DefWindowProcW(hwnd, msg, w, l) },
    }
    0
}

pub(super) struct Window {
    pub hwnd: isize,
    pub visible: bool,
    pub listening: bool,
}

impl Window {
    pub fn new() -> Option<Self> {
        let (tx, rx) = std::sync::mpsc::sync_channel(1);
        std::thread::Builder::new()
            .name("rmcsv tray".into())
            .spawn(move || {
                // SAFETY: the window and dispatch loop share a native thread.
                // The actor receives an opaque handle, never a pointer to Rust data.
                unsafe {
                    let class = WNDCLASSW {
                        hInstance: GetModuleHandleW(null()),
                        lpszClassName: w!("rmcsv.Clipboard"),
                        lpfnWndProc: Some(window_proc),
                        ..Default::default()
                    };
                    if RegisterClassW(&class) == 0 && GetLastError() != ERROR_CLASS_ALREADY_EXISTS {
                        return;
                    }
                    let hwnd = CreateWindowExW(
                        0,
                        class.lpszClassName,
                        w!("rmcsv"),
                        0,
                        0,
                        0,
                        0,
                        0,
                        null_mut(),
                        null_mut(),
                        class.hInstance,
                        null(),
                    );
                    if hwnd.is_null() {
                        return;
                    }
                    if tx.send(hwnd as isize).is_err() {
                        DestroyWindow(hwnd);
                        return;
                    }
                    let mut msg = MSG::default();
                    while GetMessageW(&mut msg, null_mut(), 0, 0) > 0 {
                        TranslateMessage(&msg);
                        DispatchMessageW(&msg);
                    }
                }
            })
            .ok()?;
        Some(Self {
            hwnd: rx.recv().ok()?,
            visible: false,
            listening: false,
        })
    }

    pub fn update(&mut self, ready: bool, snapshot: &Snapshot, listen: bool) {
        let hwnd = self.hwnd as HWND;
        // SAFETY: the window lives until Drop. The icon is a shared resource
        // embedded in this executable. Shell copies the notification data.
        unsafe {
            if self.listening != listen {
                let ok = if listen {
                    AddClipboardFormatListener(hwnd)
                } else {
                    RemoveClipboardFormatListener(hwnd)
                };
                if ok != 0 {
                    self.listening = listen;
                }
            }
            if let Ok(mut menu) = MENU.lock() {
                *menu = snapshot.menu_bar.then(|| (ready, snapshot.clone()));
            }
            if self.visible == snapshot.menu_bar {
                return;
            }
            let mut icon = NOTIFYICONDATAW {
                cbSize: size_of::<NOTIFYICONDATAW>() as u32,
                hWnd: hwnd,
                uID: 1,
                ..Default::default()
            };
            if snapshot.menu_bar {
                icon.uFlags = NIF_MESSAGE | NIF_ICON | NIF_TIP;
                icon.uCallbackMessage = CLICK;
                icon.hIcon = LoadIconW(GetModuleHandleW(null()), 1usize as _);
                if icon.hIcon.is_null() {
                    icon.hIcon = LoadIconW(null_mut(), IDI_APPLICATION);
                }
                for (out, ch) in icon.szTip.iter_mut().zip("rmcsv".encode_utf16()) {
                    *out = ch;
                }
                self.visible = Shell_NotifyIconW(NIM_ADD, &icon) != 0;
            } else {
                Shell_NotifyIconW(NIM_DELETE, &icon);
                self.visible = false;
            }
        }
    }
}

impl Drop for Window {
    fn drop(&mut self) {
        self.update(false, &Snapshot::default(), false);
        unsafe {
            PostMessageW(self.hwnd as _, EXIT, 0, 0);
        }
    }
}
