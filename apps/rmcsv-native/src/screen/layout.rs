use gpui::{prelude::*, *};
use rmcsv_core::screen::Phase;

use super::{ScreenWindow, SnapshotCopy};
use crate::ui;

const TITLE_HEIGHT: f32 = 40.;
const MIN_WIDTH: f32 = 440.;
const MIN_HEIGHT: f32 = 320.;

// A tablet's long edge should fit on the monitor even in portrait.
fn long_edge(work_height: Pixels) -> f32 {
    (f32::from(work_height) - 40.).clamp(MIN_HEIGHT, 900.) - TITLE_HEIGHT
}

pub(super) fn options(cx: &mut App) -> WindowOptions {
    let display = cx
        .active_window()
        .and_then(|active| active.update(cx, |_, w, cx| w.display(cx)).ok().flatten())
        .or_else(|| cx.primary_display());
    let display_id = display.as_ref().map(|display| display.id());
    let edge = display
        .map(|display| long_edge(display.visible_bounds().size.height))
        .unwrap_or(780.);
    let portrait = size(
        px((edge * 0.75).max(MIN_WIDTH).round()),
        px(edge + TITLE_HEIGHT),
    );
    WindowOptions {
        display_id,
        window_bounds: Some(WindowBounds::Windowed(Bounds::centered(
            display_id, portrait, cx,
        ))),
        window_min_size: Some(size(px(MIN_WIDTH), px(MIN_HEIGHT))),
        titlebar: Some(TitlebarOptions {
            title: Some("Screen Share".into()),
            appears_transparent: true,
            traffic_light_position: cfg!(target_os = "macos").then(|| point(px(14.), px(13.))),
        }),
        app_owns_titlebar_drag: true,
        ..Default::default()
    }
}

impl ScreenWindow {
    pub(super) fn fit_display(&mut self, window: &mut Window, cx: &App) {
        let Some(display) = &self.frame.snapshot.display else {
            return;
        };
        let (width, height) = (display.width, display.height);
        if self.fitted_display == Some((width, height)) {
            return;
        }

        // Wait for our last requested size to return after a presentation.
        // A user-resized window stays untouched, including on rotation.
        let expected = self.requested_size;
        let actual = window.viewport_size();
        if (actual.width - expected.width).abs() > px(1.)
            || (actual.height - expected.height).abs() > px(1.)
            || window.is_fullscreen()
            || window.is_maximized()
        {
            return;
        }
        let Some(monitor) = window.display(cx) else {
            return;
        };
        let work = monitor.visible_bounds();
        let bounds = window.bounds();
        if !bounds.is_contained_within(&work) {
            return;
        }
        // GPUI resizes from the top left. Keep that corner and leave enough
        // room for the title bar even near the edge of a small display.
        let (w, h) = (width as f32, height as f32);
        let scale = (long_edge(work.size.height) / w.max(h))
            .min(f32::from(work.right() - bounds.origin.x) / w)
            .min((f32::from(work.bottom() - bounds.origin.y) - TITLE_HEIGHT) / h);
        let target = size(
            px((w * scale).floor().max(MIN_WIDTH)),
            px((h * scale + TITLE_HEIGHT).floor().max(MIN_HEIGHT)),
        );
        self.fitted_display = Some((width, height));
        if target != expected {
            self.requested_size = target;
            window.resize(target);
        }
    }

    pub(super) fn title_bar(
        &self,
        window: &Window,
        palette: ui::Palette,
        cx: &Context<Self>,
    ) -> Div {
        let live = self.frame.snapshot.display.is_some();
        let status = match self.frame.snapshot.phase {
            _ if live => self.copy.as_ref().map_or("Live", SnapshotCopy::label),
            Phase::Waiting => "Waiting",
            Phase::Retrying => "Reconnecting…",
            Phase::Relay | Phase::Direct => "Connecting…",
            Phase::Unavailable => "Unavailable",
            Phase::Busy => "Viewer limit reached",
        };
        let dot = if live {
            0x62db91
        } else if matches!(
            self.frame.snapshot.phase,
            Phase::Retrying | Phase::Relay | Phase::Direct
        ) {
            0xdbaa58
        } else {
            palette.muted
        };
        let tool = |id: &'static str,
                    icon,
                    tip: &'static str,
                    action: fn(&mut Self, &mut Window, &mut Context<Self>)| {
            let button = ui::glyph(id, icon, tip, palette);
            if !live {
                return button.opacity(0.4).cursor_default();
            }
            ui::focusable(button, palette).on_click(cx.listener(move |this, event, window, cx| {
                if matches!(event, ClickEvent::Mouse(_)) {
                    window.focus(&this.focus, cx);
                }
                action(this, window, cx);
            }))
        };
        let (icon, tip) = self.copy_glyph();
        let actions = ui::row()
            .gap(px(6.))
            .ml(px(6.))
            .child(div().size(px(7.)).rounded_full().bg(rgb(dot)))
            .child(ui::label(status, palette))
            .child(ui::separator(palette))
            .child(
                tool("copy-snapshot", icon, tip, Self::copy_snapshot)
                    .when(self.copying(), |s| s.opacity(0.4).cursor_default()),
            )
            .child(tool(
                "rotate",
                "Rotate",
                "Rotate clockwise (R)",
                |this, _, _| this.rotate(),
            ))
            .child(tool(
                "fullscreen",
                "Maximize",
                "Full Screen (F)",
                |_, window, _| window.toggle_fullscreen(),
            ));
        ui::title_bar(window, "Screen Share".into(), div(), actions, palette)
    }
}
