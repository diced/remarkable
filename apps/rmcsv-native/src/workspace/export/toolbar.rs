use super::*;

pub(super) const HEIGHT: f32 = 44.;

pub(super) fn option(name: &'static str, active: bool, p: Palette) -> Stateful<Div> {
    // Keep the shortest keyboard path from the grid to Range, Format
    // and Export, then the selection options and document tools.
    focusable(
        row()
            .id(name)
            .role(Role::Button)
            .aria_label(name)
            .aria_selected(active)
            .cursor_pointer()
            .h(px(26.))
            .px(px(8.))
            .flex_shrink_0()
            .rounded(px(4.))
            .text_size(px(12.))
            .when(active, |s| {
                s.bg(rgb(p.selection))
                    .text_color(rgb(p.accent))
                    .font_weight(FontWeight::SEMIBOLD)
            })
            .when(!active, |s| s.hover(move |s| s.bg(rgb(p.hover))))
            .child(name),
        p,
    )
    .tab_index(1)
}

impl Workspace {
    pub(super) fn export_toolbar(&self, w: &Window, cx: &mut Cx) -> Div {
        let p = self.palette;
        let picker = self.picker.as_ref().unwrap();
        let mut presets = row()
            .p(px(2.))
            .bg(rgb(p.panel))
            .rounded(px(6.))
            .flex_shrink_0();
        for (preset, name) in [
            (Preset::All, "All pages"),
            (Preset::Current, "Current"),
            (Preset::Annotated, "Annotated"),
            (Preset::Bookmarked, "Bookmarks"),
        ] {
            if preset == Preset::Bookmarked && picker.bookmarks.len() == 0 {
                continue;
            }
            presets = presets.child(option(name, picker.preset == preset, p).on_click(
                cx.listener(move |s, event: &ClickEvent, w, cx| {
                    if let Some(picker) = &mut s.picker {
                        picker.apply(preset, cx)
                    }
                    if matches!(event, ClickEvent::Mouse(_)) {
                        w.focus(&s.focus, cx);
                    }
                    cx.notify()
                }),
            ));
        }
        let marks = picker.bookmarks.len() > 0;
        let wide = w.viewport_size().width >= px(if marks { 920. } else { 850. });
        let adjacent = picker.preset.supports_neighbors() && picker.doc.pages.len() > 1;
        let compact = marks && adjacent && !wide;
        let mut strip = row()
            .h(px(HEIGHT))
            .w_full()
            .flex_shrink_0()
            .px(px(12.))
            .gap(px(if compact { 6. } else { 10. }))
            .bg(rgb(p.bg))
            .border_b_1()
            .border_color(rgb(p.line))
            .child(presets);
        if adjacent {
            for (before, name, active) in [
                (true, "Page before", picker.before),
                (false, "Page after", picker.after),
            ] {
                strip = strip.child(
                    focusable(
                        row()
                            .id(name)
                            .role(Role::CheckBox)
                            .aria_label(name)
                            .aria_toggled(active.into())
                            .flex_shrink_0()
                            .gap(px(4.))
                            .h(px(26.))
                            .px(px(2.))
                            .rounded(px(4.))
                            .cursor_pointer()
                            .text_size(px(12.))
                            .child(check_mark(active, p))
                            .child(if wide {
                                name
                            } else if before {
                                "Before"
                            } else {
                                "After"
                            }),
                        p,
                    )
                    .tab_index(1)
                    .on_click(cx.listener(
                        move |s, event: &ClickEvent, w, cx| {
                            if let Some(picker) = &mut s.picker {
                                picker.toggle_neighbor(before, cx);
                            }
                            if matches!(event, ClickEvent::Mouse(_)) {
                                w.focus(&s.focus, cx);
                            }
                            cx.notify();
                        },
                    )),
                );
            }
        }
        strip
            .child(div().flex_1().min_w_0())
            .when(wide || !adjacent, |s| {
                s.child(label(if wide { "Page range" } else { "Range" }, p))
            })
            .child(
                div()
                    .w(px(if wide && !adjacent {
                        224.
                    } else if compact {
                        112.
                    } else {
                        154.
                    }))
                    .flex_shrink_0()
                    .child(picker.range.clone()),
            )
            .child(
                option("Clear", false, p).on_click(cx.listener(|s, _, w, cx| {
                    if let Some(picker) = &mut s.picker {
                        picker.apply(Preset::Custom, cx);
                        w.focus(&s.focus, cx);
                        cx.notify()
                    }
                })),
            )
    }
}
