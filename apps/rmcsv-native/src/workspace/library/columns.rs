//! Sort and filter the library without changing the list's position on screen.
use super::*;

impl Workspace {
    pub(super) fn column_headers(&self, compact: bool, cx: &mut Cx) -> Div {
        let v = &self.library;
        let p = self.palette;
        let filtered = v.location.filtered();
        row()
            .w_full()
            .h(px(28.))
            .flex_shrink_0()
            .px(px(12.))
            .gap(px(8.))
            .border_b_1()
            .border_color(rgb(p.line))
            .text_color(rgb(p.muted))
            .text_size(px(12.))
            .child(
                self.sort_header(SortColumn::Name, cx)
                    .flex_1()
                    .min_w_0()
                    .when(filtered, |s| {
                        let count = v.rows.len();
                        let noun = if count == 1 { "result" } else { "results" };
                        s.child(label(format!("{count} {noun}"), p).truncate())
                    }),
            )
            .child(self.kind_filter(compact, cx))
            .child(self.sort_header(SortColumn::Modified, cx).w(px(if compact {
                84.
            } else {
                122.
            })))
            .child(
                div()
                    .w(px(19.))
                    .when(v.in_recents() && v.sort.is_some(), |slot| {
                        slot.child(
                            focusable(
                                glyph("recent-order", "Clock", "Sort by last opened", p)
                                    .size(px(19.)),
                                p,
                            )
                            .on_click(cx.listener(|s, _, w, cx| s.sort_by(None, w, cx))),
                        )
                    }),
            )
    }

    fn kind_filter(&self, compact: bool, cx: &mut Cx) -> Div {
        let p = self.palette;
        let index = self.library.location.filter;
        let active = index != 0;
        let name = KINDS[index].1;
        let control = row()
            .id("filter")
            .role(Role::Button)
            .aria_label("Filter by kind")
            .aria_value(name)
            .aria_expanded(matches!(self.overlay, Some(Overlay::Filter(_))))
            .cursor_pointer()
            .flex_1()
            .min_w_0()
            .h_full()
            .gap(px(4.))
            .rounded(px(4.))
            .hover(move |s| s.bg(rgb(p.hover)))
            .tooltip(move |_, cx| {
                cx.new(|_| Tip(format!("Filter by kind · {name}"), p))
                    .into()
            })
            .when(active, |s| s.child(div().truncate().child(name)))
            .when(!active, |s| {
                s.when(!compact, |s| s.child("Kind"))
                    .when(compact, |s| s.justify_center())
                    .child(icon("Filter", 12., p.muted))
            })
            .on_click(cx.listener(|s, e: &ClickEvent, w, cx| {
                s.show_library_menu(
                    Overlay::Filter(e.position()),
                    matches!(e, ClickEvent::Keyboard(_)),
                    w,
                    cx,
                )
            }));
        row()
            .w(px(if compact && !active { 21. } else { 84. }))
            .flex_shrink_0()
            .h(px(21.))
            .when(active, |s| {
                s.text_color(rgb(p.accent)).font_weight(FontWeight::MEDIUM)
            })
            .child(focusable(control, p))
            .when(active, |s| {
                s.child(
                    focusable(
                        glyph("clear-filter", "X", "Show all types", p).size(px(18.)),
                        p,
                    )
                    .on_click(cx.listener(|s, _, w, cx| s.filter_by(0, w, cx))),
                )
            })
    }

    fn filter_by(&mut self, index: usize, w: &mut Window, cx: &mut Cx) {
        if self.library.location.filter != index {
            self.cancel_library_open();
            self.library.offline_selection.clear();
            let location = &mut self.library.location;
            let filtered = location.filtered();
            location.filter = index;
            location.filters_changed(filtered);
            self.rebuild(cx);
            self.library.scroll_to_cursor();
        }
        self.dismiss(w, cx);
    }

    fn sort_by(&self, column: Option<SortColumn>, w: &mut Window, cx: &mut Cx) {
        w.focus(&self.focus, cx);
        self.session.update(cx, |session, cx| {
            session.prefs.choose_sort(self.library.in_recents(), column);
            session.save_settings(cx);
            cx.notify();
        });
    }

    fn sort_header(&self, column: SortColumn, cx: &mut Cx) -> Stateful<Div> {
        let p = self.palette;
        let (id, title, label) = match column {
            SortColumn::Name => ("sort-name", "Name", "Sort by name"),
            SortColumn::Modified => ("sort-date", "Modified", "Sort by modified date"),
        };
        focusable(
            row()
                .id(id)
                .role(Role::Button)
                .aria_label(label)
                .cursor_pointer()
                .h_full()
                .gap(px(5.))
                .child(title)
                .hover(move |s| s.text_color(rgb(p.text)))
                .when_some(self.library.sort.filter(|o| o.column == column), |h, o| {
                    let (direction, arrow) = if o.descending() {
                        ("Descending", "ArrowDown")
                    } else {
                        ("Ascending", "ArrowUp")
                    };
                    h.aria_value(direction)
                        .text_color(rgb(p.text))
                        .child(icon(arrow, 11., p.accent))
                }),
            p,
        )
        .on_click(cx.listener(move |s, _, w, cx| s.sort_by(Some(column), w, cx)))
    }

    pub(in crate::workspace) fn filter_rows(&self, cx: &mut Cx) -> Div {
        let p = self.palette;
        let mut menu = column()
            .id("kind-filter")
            .role(Role::ListBox)
            .aria_label("Kind");
        for (i, (_, name)) in KINDS.iter().enumerate() {
            menu = menu.child(
                row()
                    .id(("kind", i))
                    .tab_index(0)
                    .focus_visible(move |s| s.bg(rgb(p.selection)))
                    .role(Role::ListBoxOption)
                    .aria_label(*name)
                    .aria_selected(i == self.library.location.filter)
                    .h(px(27.))
                    .px(px(7.))
                    .rounded(px(4.))
                    .cursor_pointer()
                    .hover(move |s| s.bg(rgb(p.hover)))
                    .child(*name)
                    .child(filler())
                    .when(i == self.library.location.filter, |s| {
                        s.child(icon("Check", 14., p.accent))
                    })
                    .on_click(cx.listener(move |s, _, w, cx| s.filter_by(i, w, cx))),
            );
        }
        column().child(menu)
    }
}
