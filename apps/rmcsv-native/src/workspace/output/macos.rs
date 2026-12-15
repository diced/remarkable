//! The pinned GPUI save helper can strip a repeated extension after AppKit
//! has confirmed the path. Use the exact URL from our native panel instead.
use std::{
    ffi::{CStr, CString, OsStr, c_char},
    os::unix::ffi::OsStrExt,
    path::PathBuf,
};
use tokio::sync::oneshot;

type Selection = anyhow::Result<Option<PathBuf>>;

unsafe extern "C" {
    fn rmcsv_save_panel(
        name: *const c_char,
        ticket: usize,
        finish: extern "C" fn(usize, *const c_char),
    );
}

extern "C" fn selected(ticket: usize, path: *const c_char) {
    // SAFETY: The panel returns the opaque sender once, including on Cancel.
    let sender = unsafe { Box::from_raw(ticket as *mut oneshot::Sender<Selection>) };
    let path = (!path.is_null()).then(|| {
        // SAFETY: AppKit lends a terminated filesystem path for this callback.
        let bytes = unsafe { CStr::from_ptr(path) }.to_bytes();
        PathBuf::from(OsStr::from_bytes(bytes))
    });
    let _ = sender.send(Ok(path));
}

pub(super) fn choose(name: &str) -> oneshot::Receiver<Selection> {
    let (sender, receiver) = oneshot::channel();
    let name = CString::new(name).expect("suggested_name removes control characters");
    let ticket = Box::into_raw(Box::new(sender)) as usize;
    // SAFETY: Swift copies the name synchronously and returns the ticket to selected.
    unsafe { rmcsv_save_panel(name.as_ptr(), ticket, selected) };
    receiver
}
