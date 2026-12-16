//! Stock Quick Settings Screen Share, scoped to a signed-in viewer window.
use std::time::Duration;

use gpui::{prelude::*, *};
use tokio::{runtime::Handle, sync::watch};
use tokio_util::sync::CancellationToken;

use crate::{
    Close, CopySnapshot, FullScreen,
    protocol::Client,
    ui::{self, Appearance},
};
use rmcsv_core::screen::{self, Phase, Snapshot};

mod copy;
mod frame;
mod layout;
use copy::SnapshotCopy;
use frame::Frame;

pub struct ScreenWindow {
    frame: Frame,
    requested_size: Size<Pixels>,
    fitted_display: Option<(usize, usize)>,
    copy: Option<SnapshotCopy>,
    latest: watch::Receiver<Snapshot>,
    focus: FocusHandle,
    rotation: watch::Sender<u8>,
    cancel: CancellationToken,
    exit_timer: Option<Task<()>>,
    trim_timer: Option<Task<()>>,
    _updates: Task<()>,
}

pub fn open(
    client: Client,
    runtime: Handle,
    cx: &mut App,
) -> anyhow::Result<WindowHandle<ScreenWindow>> {
    let options = layout::options(cx);
    cx.open_window(options, move |window, cx| {
        cx.new(|cx: &mut Context<ScreenWindow>| {
            let focus = cx.focus_handle();
            focus.focus(window, cx);
            let cancel = client.cancellation();
            let (rotation, orientation) = watch::channel(0);
            let (tx, latest) = watch::channel(Snapshot::default());
            let (visibility, visible) = watch::channel(window.is_visible());
            let shown = visible.clone();
            runtime.spawn(screen::run_with_visibility(
                client,
                tx,
                orientation,
                visible,
                cancel.clone(),
            ));
            cx.observe_window_visibility(window, move |this, state, window, cx| {
                let shown = state.is_visible();
                if visibility.send_if_modified(|current| std::mem::replace(current, shown) != shown)
                {
                    this.visibility_changed(shown, window, cx);
                }
            })
            .detach();
            cx.observe_window_bounds(window, |this, window, cx| {
                if window.is_fullscreen() {
                    window.focus(&this.focus, cx);
                } else {
                    this.exit_timer = None;
                    this.fit_display(window, cx);
                }
            })
            .detach();
            let updates = ScreenWindow::watch_frames(latest.clone(), shown, runtime, window, cx);
            cx.on_release(|this, cx| {
                this.cancel.cancel();
                this.frame.release(cx);
            })
            .detach();
            ScreenWindow {
                frame: Frame::default(),
                requested_size: window.viewport_size(),
                fitted_display: None,
                copy: None,
                latest,
                focus,
                rotation,
                cancel,
                exit_timer: None,
                trim_timer: None,
                _updates: updates,
            }
        })
    })
}

impl ScreenWindow {
    fn watch_frames(
        mut rx: watch::Receiver<Snapshot>,
        mut shown: watch::Receiver<bool>,
        runtime: Handle,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) -> Task<()> {
        cx.spawn_in(window, async move |view, cx| {
            // Prepare one frame at a time, coalescing newer updates. A static
            // page needs a visibility wake-up as well after its tiles are trimmed.
            loop {
                let change = tokio::select! {
                    signal = rx.changed() => signal,
                    signal = shown.changed() => signal,
                };
                if change.is_err() {
                    break;
                }
                let snapshot = rx.borrow_and_update().clone();
                if !*shown.borrow_and_update() && snapshot.display.is_some() {
                    continue;
                }
                let Ok(old) = view.read_with(cx, |this, _| this.frame.clone()) else {
                    return;
                };
                let Ok(frame) = old.prepare(snapshot, &runtime).await else {
                    break;
                };
                if view
                    .update_in(cx, |this, w, cx| this.present(frame, w, cx))
                    .is_err()
                {
                    return;
                }
            }
            // A failed conversion or a closed stream must never leave a
            // detached connection or a frozen page marked Live.
            let _ = view.update_in(cx, |this, window, cx| {
                this.cancel.cancel();
                this.present(Frame::status(Phase::Unavailable), window, cx);
            });
        })
    }

    fn present(&mut self, frame: Frame, window: &mut Window, cx: &mut Context<Self>) {
        if frame.snapshot.display.is_some() {
            // A share can end or change transports during conversion.
            let current = self.latest.borrow();
            if !window.is_visible()
                || current.display.is_none()
                || current.phase != frame.snapshot.phase
            {
                return;
            }
            if self.frame.snapshot.phase != frame.snapshot.phase {
                self.copy = None;
            }
        } else {
            // Release old pixels on disconnect even if the window is covered.
            self.copy = None;
            self.trim_timer = None;
            window.focus(&self.focus, cx);
        }
        self.frame.replace(frame, window);
        self.fit_display(window, cx);
        self.update_fullscreen(window, cx);
        if window.is_visible() {
            cx.notify();
        }
    }

    fn visibility_changed(&mut self, shown: bool, window: &mut Window, cx: &mut Context<Self>) {
        self.trim_timer = None;
        if shown {
            let current = self.latest.borrow();
            if current.display.is_none() && self.frame.snapshot.display.is_some() {
                self.frame.replace(Frame::status(current.phase), window);
            }
            cx.notify();
            return;
        }

        self.exit_timer = None;
        self.copy = None;
        if self.frame.snapshot.display.is_some() {
            // Keep a quick app switch cheap. The decoder retains its own
            // tiles for deltas, so a covered window can drop the GPUI copy.
            self.trim_timer = Some(cx.spawn_in(window, async |view, cx| {
                cx.background_executor()
                    .timer(Duration::from_secs(10))
                    .await;
                let _ = view.update_in(cx, |this, window, _| {
                    if !window.is_visible() {
                        this.frame
                            .replace(Frame::status(this.frame.snapshot.phase), window);
                    }
                });
            }));
        }
    }

    fn update_fullscreen(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        // Keep a presentation fullscreen through a short handoff. Changing
        // between retrying, direct and relay must not restart the timer.
        if self.frame.snapshot.display.is_some() || !window.is_fullscreen() || !window.is_visible()
        {
            self.exit_timer = None;
        } else if matches!(
            self.frame.snapshot.phase,
            Phase::Waiting | Phase::Unavailable | Phase::Busy
        ) {
            self.exit_timer = None;
            window.toggle_fullscreen();
        } else if self.exit_timer.is_none() {
            self.exit_timer = Some(cx.spawn_in(window, async |view, cx| {
                cx.background_executor()
                    .timer(Duration::from_secs(15))
                    .await;
                let _ = view.update_in(cx, |this, window, _| {
                    // A recovered stream must keep its presentation fullscreen.
                    if window.is_visible()
                        && window.is_fullscreen()
                        && this.latest.borrow().display.is_none()
                    {
                        window.toggle_fullscreen();
                    }
                });
            }));
        }
    }

    fn rotate(&self) {
        self.rotation.send_modify(|turn| *turn = (*turn + 1) % 4);
    }
}

impl Render for ScreenWindow {
    fn render(&mut self, window: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let palette = Appearance::Dark.palette(window);
        let fullscreen = window.is_fullscreen();
        let live = self.frame.snapshot.display.is_some();
        ui::column()
            .track_focus(&self.focus)
            .key_context("ScreenShare")
            .size_full()
            .bg(rgb(if fullscreen { 0 } else { palette.canvas }))
            .text_size(px(13.))
            .text_color(rgb(palette.text))
            .on_action(|_: &Close, window, _| window.remove_window())
            .when(live, |root| {
                root.on_action(
                    cx.listener(|this, _: &CopySnapshot, window, cx| {
                        this.copy_snapshot(window, cx)
                    }),
                )
            })
            .on_action(move |_: &FullScreen, window, _| {
                if fullscreen || live {
                    window.toggle_fullscreen();
                }
            })
            .on_key_down(cx.listener(|this, event: &KeyDownEvent, window, cx| {
                let modifiers = event.keystroke.modifiers;
                let live = this.frame.snapshot.display.is_some();
                match event.keystroke.key.as_str() {
                    "escape" if window.is_fullscreen() && !event.is_held => {
                        window.toggle_fullscreen()
                    }
                    "f" if !event.is_held
                        && !modifiers.modified()
                        && (live || window.is_fullscreen()) =>
                    {
                        window.toggle_fullscreen()
                    }
                    "r" if live && !event.is_held && !modifiers.modified() => this.rotate(),
                    "tab" if live && !window.is_fullscreen() => {
                        if modifiers == Modifiers::shift() {
                            window.focus_prev(cx);
                        } else if !modifiers.modified() {
                            window.focus_next(cx);
                        }
                    }
                    _ => {}
                }
            }))
            .when(!fullscreen, |root| {
                root.child(self.title_bar(window, palette, cx))
            })
            .map(|root| {
                if live {
                    let frame = self.frame.clone();
                    root.child(
                        div()
                            .id("tablet")
                            .role(Role::Button)
                            .aria_label(if fullscreen {
                                "Exit full screen"
                            } else {
                                "Show full screen"
                            })
                            .flex_1()
                            .min_h_0()
                            .w_full()
                            .overflow_hidden()
                            .on_click(|_, window, _| window.toggle_fullscreen())
                            .child(
                                canvas(
                                    |_, _, _| (),
                                    move |bounds, _, window, _| {
                                        frame.paint(bounds, window);
                                    },
                                )
                                .size_full(),
                            ),
                    )
                } else {
                    root.child(
                        ui::row()
                            .id("screen-status")
                            .flex_1()
                            .justify_center()
                            .when(fullscreen, |s| {
                                s.role(Role::Button)
                                    .aria_label("Exit full screen")
                                    .on_click(|_, window, _| window.toggle_fullscreen())
                            })
                            .px(px(16.))
                            .text_center()
                            .text_color(rgb(palette.muted))
                            .when(!fullscreen, |s| s.child(self.frame.snapshot.hint())),
                    )
                }
            })
    }
}
