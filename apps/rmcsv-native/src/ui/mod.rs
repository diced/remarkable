mod debounce;
mod rows;
mod scrollbar;
pub use debounce::Debounce;
pub use rows::{grid_target, list_target, preview_list, visible_grid_cursor};
pub use scrollbar::scroll_list;
pub mod field;
mod theme;
pub use theme::*;

use gpui::{prelude::*, *};
mod icons;
pub use icons::Icons;
pub fn icon(name: &'static str, size: f32, color: u32) -> Svg {
    svg()
        .path(name)
        .size(px(size))
        .flex_shrink_0()
        .text_color(rgb(color))
}

pub fn row() -> Div {
    div().flex().flex_row().items_center()
}

pub fn column() -> Div {
    div().flex().flex_col().min_h_0().min_w_0()
}

pub fn filler() -> Div {
    div().flex_1().min_w_0()
}

pub fn separator(p: Palette) -> Div {
    div().w(px(1.)).h(px(15.)).mx(px(4.)).bg(rgb(p.line))
}

pub fn title_bar(
    window: &Window,
    title: String,
    leading: impl IntoElement,
    trailing: impl IntoElement,
    palette: Palette,
) -> Div {
    let fullscreen = window.is_fullscreen();
    let captions = cfg!(windows) && !fullscreen;
    let traffic_lights = cfg!(target_os = "macos") && !fullscreen;
    let title = SharedString::from(title);
    let drag = row()
        .id("drag-title")
        .h_full()
        .flex_1()
        .min_w_0()
        .px(px(6.))
        .font_weight(FontWeight::SEMIBOLD)
        .when(!fullscreen, |s| {
            s.window_control_area(WindowControlArea::Drag)
        })
        .when(traffic_lights, |s| {
            s.on_mouse_down(MouseButton::Left, |event, window, cx| {
                if event.click_count == 2 {
                    window.zoom_window()
                } else {
                    window.start_window_move()
                }
                cx.stop_propagation();
            })
        })
        .child(div().truncate().child(title.clone()))
        .when(title.len() > 12, |s| {
            s.tooltip(move |_, cx| cx.new(|_| Tip(title.to_string(), palette)).into())
        });
    row()
        .w_full()
        .flex_shrink_0()
        .h(px(40.))
        .pl(px(if traffic_lights { 82. } else { 10. }))
        .pr(px(if captions { 0. } else { 10. }))
        .bg(rgb(palette.panel))
        .border_b_1()
        .border_color(rgb(palette.line))
        .child(leading)
        .child(drag)
        .child(trailing)
        .when(captions, |bar| bar.child(caption_buttons(window, palette)))
}

// GPUI routes these hit areas through Windows' non-client messages for
// Snap Layouts, dragging, double-click maximize and normal close handling.
fn caption_buttons(window: &Window, p: Palette) -> Div {
    let maximize = if window.is_maximized() {
        (WindowControlArea::Max, "Restore", "\u{e923}")
    } else {
        (WindowControlArea::Max, "Maximize", "\u{e922}")
    };
    let buttons = [
        (WindowControlArea::Min, "Minimize", "\u{e921}"),
        maximize,
        (WindowControlArea::Close, "Close", "\u{e8bb}"),
    ];
    row()
        .h_full()
        .flex_shrink_0()
        .ml(px(6.))
        .font_family("Segoe MDL2 Assets")
        .text_size(px(10.))
        .children(buttons.map(|(area, label, icon)| {
            row()
                .id(label)
                .role(Role::Button)
                .aria_label(label)
                .occlude()
                .w(px(42.))
                .h_full()
                .justify_center()
                .hover(move |s| {
                    if area == WindowControlArea::Close {
                        s.bg(rgb(0xc42b1c)).text_color(white())
                    } else {
                        s.bg(rgb(p.hover))
                    }
                })
                .window_control_area(area)
                .on_a11y_action(AccessibleAction::Click, move |_, w, cx| match area {
                    WindowControlArea::Min => w.minimize_window(),
                    WindowControlArea::Max => w.zoom_window(),
                    WindowControlArea::Close => w.dispatch_action(Box::new(crate::Close), cx),
                    WindowControlArea::Drag => {}
                })
                .child(icon)
        }))
}

pub struct Tip(pub String, pub Palette);
impl Render for Tip {
    fn render(&mut self, _: &mut Window, _: &mut Context<Self>) -> impl IntoElement {
        div()
            .max_w(px(410.))
            .bg(rgb(self.1.bg))
            .border_1()
            .border_color(rgb(self.1.line))
            .shadow_sm()
            .rounded(px(5.))
            .text_size(px(12.))
            .text_color(rgb(self.1.text))
            .px(px(7.))
            .py(px(3.))
            .child(self.0.clone())
    }
}

pub fn offline_mark(p: Palette) -> Stateful<Div> {
    row()
        .id("local")
        .role(Role::Note)
        .aria_label("Available offline")
        .tooltip(move |_, cx| cx.new(|_| Tip("Available offline".into(), p)).into())
        .child(icon("Offline", 14., p.muted))
}

pub fn page_warning(message: std::sync::Arc<str>, p: Palette) -> Stateful<Div> {
    row()
        .id("page-warning")
        .role(Role::Note)
        .aria_label(message.to_string())
        .tooltip(move |_, cx| cx.new(|_| Tip(message.to_string(), p)).into())
        .child(icon("CircleAlert", 14., p.warning))
}

pub fn glyph(
    id: impl Into<ElementId>,
    name: &'static str,
    label: impl Into<SharedString>,
    p: Palette,
) -> Stateful<Div> {
    let label = label.into();
    row()
        .id(id)
        .aria_label(label.clone())
        .role(Role::Button)
        .size(px(28.))
        .justify_center()
        .flex_shrink_0()
        .cursor_pointer()
        .rounded(px(5.))
        .hover(move |s| s.bg(rgb(p.hover)))
        .active(move |s| s.bg(rgb(p.selection)))
        .tooltip(move |_, cx| cx.new(|_| Tip(label.to_string(), p)).into())
        .child(icon(name, 16., p.text))
}

pub fn check_mark(checked: bool, p: Palette) -> Div {
    row()
        .size(px(15.))
        .flex_shrink_0()
        .rounded(px(4.))
        .border_1()
        .border_color(rgb(if checked { p.accent } else { p.muted }))
        .justify_center()
        .when(checked, |s| {
            s.bg(rgb(p.accent)).child(icon("Check", 12., p.on_accent))
        })
}

// The file list and page grids handle arrows and remain a single Tab stop.
pub fn focusable(element: Stateful<Div>, p: Palette) -> Stateful<Div> {
    element.tab_index(0).focus_visible(move |s| {
        // GPUI paints a solid shadow behind transparent controls. Mask its
        // center and leave a small gap around filled primary buttons.
        let ring = |color, width| {
            BoxShadow::new(px(0.), px(0.), rgb(color).into()).spread_radius(px(width))
        };
        s.shadow(vec![ring(p.accent, 2.5), ring(p.bg, 1.)])
    })
}

pub fn checkbox(label: &'static str, checked: bool, p: Palette) -> Stateful<Div> {
    row()
        .id(label)
        .role(Role::CheckBox)
        .aria_toggled(checked.into())
        .aria_label(label)
        .h(px(26.))
        .gap(px(6.))
        .cursor_pointer()
        .child(check_mark(checked, p))
        .child(label)
}

pub fn segmented(p: Palette) -> Div {
    row()
        .flex_shrink_0()
        .h(px(28.))
        .p(px(2.))
        .gap(px(2.))
        .rounded(px(7.))
        .bg(rgb(p.hover))
}

pub fn segment(
    id: impl Into<ElementId>,
    name: &'static str,
    active: bool,
    p: Palette,
) -> Stateful<Div> {
    let choice = row()
        .id(id)
        .role(Role::Button)
        .aria_label(name)
        .aria_toggled(active.into())
        .justify_center()
        .h(px(24.))
        .px(px(10.))
        .flex_shrink_0()
        .rounded(px(5.))
        .text_size(px(12.))
        .font_weight(FontWeight::MEDIUM)
        .cursor_pointer()
        .when(active, |s| {
            s.bg(rgb(p.segment)).text_color(rgb(p.text)).shadow_sm()
        })
        .when(!active, |s| {
            s.text_color(rgb(p.muted))
                .hover(move |s| s.text_color(rgb(p.text)).bg(rgb(p.panel)))
        })
        .child(name);
    focusable(choice, p)
}

pub fn button(
    id: impl Into<ElementId>,
    label: impl Into<SharedString>,
    primary: bool,
    p: Palette,
) -> Stateful<Div> {
    let label = label.into();
    row()
        .id(id)
        .role(Role::Button)
        .aria_label(label.clone())
        .h(px(28.))
        .px(px(11.))
        .gap(px(5.))
        .flex_shrink_0()
        .justify_center()
        .text_size(px(13.))
        .rounded(px(5.))
        .cursor_pointer()
        .font_weight(FontWeight::MEDIUM)
        .when(primary, |s| {
            s.bg(rgb(p.accent))
                .text_color(rgb(p.on_accent))
                .hover(|s| s.opacity(0.87))
        })
        .when(!primary, |s| {
            s.border_1()
                .border_color(rgb(p.line))
                .bg(rgb(p.bg))
                .hover(move |s| s.bg(rgb(p.hover)))
        })
        .child(label)
}

pub fn label(value: impl Into<SharedString>, p: Palette) -> Div {
    div()
        .text_size(px(12.))
        .text_color(rgb(p.muted))
        .child(value.into())
}
