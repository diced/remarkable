//! Copy the frame on screen at the time of the request. No per-frame encoding.
use anyhow::{Result, ensure};
use gpui::{prelude::*, *};
use image::{GenericImage, ImageEncoder, RgbaImage, codecs::png::PngEncoder};
use rmcsv_core::screen::{Display, Phase};
use std::time::Duration;
use tokio_util::sync::CancellationToken;

use super::ScreenWindow;
use crate::clipboard::{Page, PageCopy};

pub(super) struct SnapshotCopy {
    state: State,
    _task: Task<()>,
}

enum State {
    Preparing,
    Copied,
    Failed,
}

impl SnapshotCopy {
    pub(super) fn label(&self) -> &'static str {
        match self.state {
            State::Preparing => "Copying…",
            State::Copied => "Copied",
            State::Failed => "Not copied",
        }
    }
}

impl ScreenWindow {
    pub(super) fn copying(&self) -> bool {
        matches!(
            self.copy.as_ref().map(|copy| &copy.state),
            Some(State::Preparing)
        )
    }

    fn copy_source(&self, window: &Window) -> Option<&Display> {
        let frame = &self.frame.snapshot;
        if !window.is_visible()
            || self.cancel.is_cancelled()
            || self.latest.is_closed()
            || !matches!(frame.phase, Phase::Direct | Phase::Relay)
        {
            return None;
        }
        let latest = self.latest.borrow();
        if latest.phase != frame.phase || latest.display.is_none() {
            return None;
        }
        frame.display.as_ref()
    }

    pub(super) fn copy_snapshot(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        if self.copying() {
            return;
        }
        let Some(display) = self.copy_source(window).cloned() else {
            return;
        };
        let request = PageCopy::begin();
        let cancel = self.cancel.child_token();
        let guard = cancel.clone().drop_guard();
        let preparation = cx.background_spawn(async move { prepare(display, request, cancel) });
        let task = cx.spawn_in(window, async move |view, cx| {
            // Closing, hiding or disconnecting drops this task. The worker
            // owns only the clicked tiles and a child cancellation token.
            let _guard = guard;
            let result = preparation.await;
            let show_feedback = view.update_in(cx, |this, window, cx| {
                if this.copy_source(window).is_none() {
                    this.copy = None;
                    return false;
                }
                let Some(copy) = &mut this.copy else {
                    return false;
                };
                let copied = result
                    .and_then(|(request, page)| request.finish(page))
                    .is_ok();
                if window.is_fullscreen() {
                    this.copy = None;
                    return false;
                }
                copy.state = if copied { State::Copied } else { State::Failed };
                cx.notify();
                true
            });
            if matches!(show_feedback, Ok(true)) {
                cx.background_executor().timer(Duration::from_secs(2)).await;
                let _ = view.update_in(cx, |this, window, cx| {
                    this.copy = None;
                    if window.is_visible() && !window.is_fullscreen() {
                        cx.notify();
                    }
                });
            }
        });
        self.copy = Some(SnapshotCopy {
            state: State::Preparing,
            _task: task,
        });
        if !window.is_fullscreen() {
            cx.notify();
        }
    }

    pub(super) fn copy_glyph(&self) -> (&'static str, &'static str) {
        match self.copy.as_ref().map(|copy| &copy.state) {
            Some(State::Preparing) => ("Clipboard", "Copying snapshot…"),
            Some(State::Copied) => ("Check", "Snapshot copied"),
            Some(State::Failed) => ("CircleAlert", "Snapshot not copied. Try again."),
            _ if cfg!(windows) => ("Clipboard", "Copy snapshot as PNG  Ctrl+Shift+C"),
            _ => ("Clipboard", "Copy snapshot as PNG  ⌘⇧C"),
        }
    }
}

fn prepare(
    display: Display,
    request: PageCopy,
    cancel: CancellationToken,
) -> Result<(PageCopy, Page)> {
    let check = || {
        ensure!(!cancel.is_cancelled(), "Copy cancelled.");
        request.check()
    };
    check()?;
    // The decoder already oriented these tiles. The red pen cursor is
    // drawn separately by the viewer and does not belong in the image.
    let mut pixels = RgbaImage::new(display.width as u32, display.height as u32);
    for tile in display.tiles.iter() {
        check()?;
        pixels.copy_from(tile.image.as_ref(), tile.x as u32, tile.y as u32)?;
    }
    drop(display);
    for pixel in pixels.pixels_mut() {
        pixel.0.swap(0, 2); // GPUI BGRA to PNG RGBA
    }
    check()?;
    let mut png = Vec::new();
    PngEncoder::new(&mut png).write_image(
        &pixels,
        pixels.width(),
        pixels.height(),
        image::ExtendedColorType::Rgba8,
    )?;
    let page = Page::prepare(png, pixels, check)?;
    Ok((request, page))
}
