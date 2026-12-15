use super::EVENTS;
use std::ffi::{CStr, c_char};

unsafe extern "C" {
    fn rmcsv_clipboard_start(observer: extern "C" fn(*const u8, usize));
    fn rmcsv_clipboard_stop();
    fn rmcsv_tray_library_ready(ready: bool);
    fn rmcsv_pasteboard_version() -> isize;
    fn rmcsv_copy_page(version: isize, png: *const u8, count: usize) -> i32;
    fn rmcsv_clipboard_action(action: *const c_char, value: i32);
}

extern "C" fn on_change(bytes: *const u8, length: usize) {
    if bytes.is_null() || length == 0 {
        return;
    }
    // SAFETY: Swift owns the buffer until the callback returns.
    let data = unsafe { std::slice::from_raw_parts(bytes, length) };
    if let Some(tx) = EVENTS.get()
        && let Ok(event) = serde_json::from_slice(data)
    {
        let _ = tx.send(event);
    }
}

pub(super) async fn protect(dir: &std::path::Path) -> std::io::Result<()> {
    use std::process::Stdio;
    let helper = std::env::current_exe()?.with_file_name("rmcsv-link");
    let result = tokio::process::Command::new(helper)
        .arg("protect")
        .arg("--state")
        .arg(dir)
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .kill_on_drop(true)
        .status()
        .await?;
    if !result.success() {
        return Err(std::io::Error::other(
            "Could not protect clipboard pairing.",
        ));
    }
    Ok(())
}

pub(super) fn start(ready: bool, _: &tokio::runtime::Handle) {
    // SAFETY: the host starts on the AppKit thread with a static callback.
    unsafe { rmcsv_clipboard_start(on_change) };
    set_ready(ready);
}

pub(super) fn set_ready(ready: bool) {
    // SAFETY: GPUI runs session observers on the AppKit thread.
    unsafe { rmcsv_tray_library_ready(ready) };
}

pub(super) fn stop() -> impl Future<Output = ()> {
    // SAFETY: the host releases its callback synchronously on the main thread.
    unsafe { rmcsv_clipboard_stop() };
    std::future::ready(())
}

pub(super) fn action(name: &'static CStr, value: i32) {
    // SAFETY: window actions run on the main thread and use static C strings.
    unsafe { rmcsv_clipboard_action(name.as_ptr(), value) };
}

pub(super) type Version = isize;

pub(super) fn version() -> Version {
    // SAFETY: called by a Mac window action on the main thread.
    unsafe { rmcsv_pasteboard_version() }
}

pub(crate) struct Page(Vec<u8>);
impl Page {
    pub(crate) fn prepare(
        png: Vec<u8>,
        _pixels: image::RgbaImage,
        check: impl Fn() -> anyhow::Result<()>,
    ) -> anyhow::Result<Self> {
        check()?;
        Ok(Self(png))
    }
}

pub(super) fn copy_page(version: Version, page: Page) -> Result<(), &'static str> {
    // SAFETY: the UI callback runs on the main thread. Swift copies the slice synchronously.
    match unsafe { rmcsv_copy_page(version, page.0.as_ptr(), page.0.len()) } {
        1 => Ok(()),
        -1 => Err("Clipboard changed. Kept the newer item."),
        _ => Err("Could not copy the page."),
    }
}
