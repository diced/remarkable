use super::*;
const HEIGHT: f32 = 48.;

fn result_footer(p: Palette) -> Div {
    row()
        .mt(px(4.))
        .min_h(px(24.))
        .line_height(px(16.))
        .border_t_1()
        .border_color(rgb(p.line))
        .pt(px(5.))
        .px(px(7.))
        .gap(px(12.))
}

fn search_hint() -> Div {
    row().min_h(px(20.)).px(px(7.)).gap(px(8.))
}

impl Workspace {
    pub(in crate::workspace) fn quick_open_view(&self, picker: &QuickOpen, cx: &mut Cx) -> Div {
        let p = self.palette;
        let count = picker.rows.len();
        let body = column().w(px(484.)).gap(px(8.)).child(self.value.clone());
        let footer = self.quick_footer(picker, cx);
        if count == 0 {
            return body.child(footer);
        }
        let list = uniform_list(
            "quick-open-list",
            count,
            cx.processor(move |s, range: std::ops::Range<usize>, _, cx| {
                let Some(Overlay::QuickOpen(picker)) = &s.overlay else {
                    return Vec::new();
                };
                range
                    .filter_map(|i| s.quick_open_row(picker, i, cx))
                    .collect()
            }),
        );
        body.child(
            column()
                .child(
                    scroll_list("quick-results", list, &picker.scroll, p)
                        .h(px(count.min(VISIBLE_ROWS) as f32 * HEIGHT)),
                )
                .child(footer),
        )
    }

    fn quick_open_row(&self, picker: &QuickOpen, i: usize, cx: &Cx) -> Option<Stateful<Div>> {
        let p = self.palette;
        let target = picker.rows.get(i)?.clone();
        let doc = picker.document(&target)?;
        let (shape, kind) = file_row::kind(doc);
        let active = picker.cursor == Some(i);
        let name = path(doc);
        let (caption, detail, description) = if let Some(hit) = &target.page {
            let suffix = if hit.approximate {
                " · Possible match"
            } else {
                ""
            };
            let page = format!("Page {}{suffix}", hit.page + 1);
            let description = format!("{name}, {page}, {}", hit.excerpt.text);
            (
                page,
                div()
                    .text_size(px(12.))
                    .child(ink::highlighted(&hit.excerpt, p)),
                description,
            )
        } else {
            let folder = if doc.folder.is_empty() {
                "My files".to_owned()
            } else {
                doc.folder.replace('/', " / ")
            };
            (kind.to_owned(), label(folder, p), format!("{kind} {name}"))
        };
        Some(
            row()
                .id(("quick-result", i))
                .role(Role::ListBoxOption)
                .aria_label(description)
                .aria_selected(active)
                .aria_position_in_set(i + 1)
                .aria_size_of_set(picker.rows.len())
                .h(px(HEIGHT))
                .pl(px(8.))
                .pr(px(14.))
                .w_full()
                .gap(px(8.))
                .rounded(px(5.))
                .cursor_pointer()
                .when(active, |r| r.bg(rgb(p.selection)))
                .when(!active, |r| r.hover(move |r| r.bg(rgb(p.hover))))
                .child(icon(
                    shape,
                    16.,
                    if active || doc.kind == "folder" {
                        p.accent
                    } else {
                        p.muted
                    },
                ))
                .child(
                    column()
                        .flex_1()
                        .min_w_0()
                        .gap(px(2.))
                        .child(
                            row()
                                .gap(px(8.))
                                .child(
                                    div()
                                        .font_weight(FontWeight::SEMIBOLD)
                                        .truncate()
                                        .flex_1()
                                        .min_w_0()
                                        .child(doc.title.clone()),
                                )
                                .child(label(caption, p).flex_shrink_0()),
                        )
                        .child(detail.truncate()),
                )
                .tooltip(move |_, cx| cx.new(|_| Tip(name.clone(), p)).into())
                .on_click(cx.listener(move |s, e: &ClickEvent, w, cx| {
                    if let Some(Overlay::QuickOpen(picker)) = &s.overlay
                        && picker
                            .rows
                            .get(i)
                            .is_some_and(|current| current.same(&target))
                    {
                        s.open_match(&target, e.modifiers(), w, cx);
                    }
                })),
        )
    }

    fn quick_footer(&self, picker: &QuickOpen, cx: &Cx) -> Div {
        let p = self.palette;
        let progress = &picker.ink.progress;
        let empty = picker.rows.is_empty();
        if picker.query.is_empty() && empty {
            return search_hint().child(label("No files or folders yet", p));
        }
        if picker.too_long {
            return search_hint().child(label("Try a shorter search", p));
        }
        let count = picker.rows.len();
        let summary = if picker.query.is_empty() {
            "Suggested".to_owned()
        } else if progress.limited || picker.candidates.len() > LIMIT {
            format!("{count}+ results")
        } else if count == 1 {
            "1 result".into()
        } else {
            format!("{count} results")
        };
        let status = if picker.ink.busy() {
            if progress.total > 0 {
                format!(
                    "Searching handwriting · {} of {}",
                    progress.scanned, progress.total
                )
            } else {
                "Searching handwriting…".into()
            }
        } else if let Some(warning) = progress.warning {
            warning.into()
        } else if progress.partial {
            "Some pages couldn’t be searched.".into()
        } else if empty {
            "No matches".into()
        } else if let Some(doc) = picker.selected_file() {
            match (cfg!(windows), doc.kind == "folder") {
                (true, true) => "Shift+Enter   Show in folder",
                (true, false) => "Shift+Enter   Show in folder     Ctrl+Enter   New window",
                (false, true) => "⇧↩   Show in folder",
                (false, false) => "⇧↩   Show in folder     ⌘↩   New window",
            }
            .into()
        } else if picker.cursor.is_none() {
            "Select a result".into()
        } else if cfg!(windows) {
            "Enter   Open page".into()
        } else {
            "↩   Open page".into()
        };
        if empty {
            search_hint()
        } else {
            result_footer(p)
                .child(label(summary, p).flex_shrink_0())
                .child(filler())
        }
        .child(label(status, p).truncate().min_w_0())
        .when(progress.partial && progress.done, |r| {
            r.child(
                focusable(button("retry-ink", "Retry", false, p).h(px(23.)), p).on_click(
                    cx.listener(|s, _, w, cx| {
                        if let Some(Overlay::QuickOpen(picker)) = &mut s.overlay {
                            let selected = picker.selection().cloned();
                            picker.ink = InkSearch::default();
                            picker.update_ink(&s.library, &s.session, cx);
                            picker.merge(selected);
                            w.focus(&s.value.focus_handle(cx), cx);
                            cx.notify();
                        }
                    }),
                ),
            )
        })
    }
}
