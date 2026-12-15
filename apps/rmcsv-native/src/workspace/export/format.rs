//! The format control owns its popup and returns focus there after a keyboard choice.
use super::*;

impl Picker {
    pub(super) fn set_format(&mut self, index: usize) {
        self.menu = None;
        self.format = index;
        self.saved = false;
    }
}

impl Workspace {
    pub(super) fn format_button(&self, picker: &Picker, cx: &mut Cx) -> Stateful<Div> {
        let p = self.palette;
        let format = picker.formats[picker.format].1;
        row()
            .id("format")
            .track_focus(&picker.format_focus)
            .focus_visible(move |s| s.border_color(rgb(p.accent)))
            .role(Role::Button)
            .aria_label("File format")
            .aria_value(format)
            .aria_expanded(picker.menu.is_some())
            .cursor_pointer()
            .gap(px(6.))
            .px(px(9.))
            .w(px(178.))
            .h(px(28.))
            .rounded(px(5.))
            .border_1()
            .border_color(rgb(p.line))
            .bg(rgb(p.bg))
            .hover(move |s| s.bg(rgb(p.hover)))
            .child(format)
            .child(filler())
            .child(icon("ExpandArrow", 13., p.muted))
            .on_click(cx.listener(|s, _, w, cx| {
                if let Some(picker) = &mut s.picker {
                    picker.menu = Some(picker.format);
                }
                w.focus(&s.focus, cx);
                cx.notify();
            }))
    }

    pub(super) fn format_popup(&self, highlight: usize, cx: &mut Cx) -> Div {
        let picker = self.picker.as_ref().unwrap();
        let p = self.palette;
        let mut menu = column()
            .absolute()
            .right(px(112.))
            .bottom(px(41.))
            .w(px(207.))
            .occlude()
            .p(px(4.))
            .bg(rgb(p.bg))
            .border_1()
            .border_color(rgb(p.line))
            .rounded(px(8.))
            .shadow_lg();
        for (index, (format, name)) in picker.formats.iter().enumerate() {
            if index > 0
                && matches!(picker.formats[index - 1].0, Format::Svg)
                && *format != Format::Svg
            {
                menu = menu.child(div().my(px(4.)).h(px(1.)).bg(rgb(p.line)));
            }
            menu = menu.child(
                row()
                    .id(("format", index))
                    .role(Role::MenuItem)
                    .aria_label(*name)
                    .aria_selected(index == picker.format)
                    .cursor_pointer()
                    .h(px(28.))
                    .px(px(6.))
                    .gap(px(6.))
                    .rounded(px(4.))
                    .when(index == highlight, |s| s.bg(rgb(p.selection)))
                    .hover(move |s| s.bg(rgb(p.hover)))
                    .child(div().w(px(16.)).when(index == picker.format, |s| {
                        s.child(icon("Check", 14., p.accent))
                    }))
                    .child(*name)
                    .on_click(cx.listener(move |s, _, _, cx| {
                        if let Some(picker) = &mut s.picker {
                            picker.set_format(index)
                        }
                        cx.notify()
                    })),
            );
        }
        div()
            .absolute()
            .inset_0()
            .child(div().absolute().inset_0().occlude().on_mouse_down(
                MouseButton::Left,
                cx.listener(|s, _, _, cx| {
                    if let Some(picker) = &mut s.picker {
                        picker.menu = None;
                    }
                    cx.notify()
                }),
            ))
            .child(menu)
    }
}
