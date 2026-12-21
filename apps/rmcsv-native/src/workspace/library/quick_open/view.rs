use super::*;

const HEIGHT: f32 = 48.;

impl Workspace {
    pub(in crate::workspace) fn quick_open_view(&self, picker: &QuickOpen, cx: &mut Cx) -> Div {
        // Keep the field and footer anchored while filenames and ink arrive separately.
        let results = self.quick_results(picker, cx);
        column()
            .w(px(484.))
            .child(self.value.clone())
            .child(results.mt(px(8.)).h(px(VISIBLE_ROWS as f32 * HEIGHT)))
            .child(self.quick_footer(picker, cx))
    }

    fn quick_results(&self, picker: &QuickOpen, cx: &mut Cx) -> Div {
        let count = picker.rows.len();
        if count == 0 {
            // A new query can briefly have no rows while the index catches up.
            if picker.ink.busy() {
                return column();
            }
            let hint = if picker.query.is_empty() {
                "No files or folders yet"
            } else if picker.too_long {
                "Try a shorter search"
            } else if picker.ink.progress.partial {
                "No matches on the pages searched"
            } else {
                "No matches"
            };
            return row().justify_center().child(label(hint, self.palette));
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
        scroll_list("quick-results", list, &picker.scroll, self.palette)
    }

    fn quick_open_row(&self, picker: &QuickOpen, i: usize, cx: &Cx) -> Option<Stateful<Div>> {
        let p = self.palette;
        let target = picker.rows.get(i)?.clone();
        let doc = picker.document(&target)?;
        let (shape, kind) = file_row::kind(doc);
        let active = picker.active_row() == Some(i);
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
        let count = picker.rows.len();
        let summary = if count == 0 {
            String::new()
        } else if picker.query.is_empty() {
            "Suggested".to_owned()
        } else if progress.limited || picker.candidates.len() > LIMIT {
            format!("{count}+ results")
        } else if count == 1 {
            "1 result".into()
        } else {
            format!("{count} results")
        };
        let status = if picker.ink.busy() && progress.total > 0 {
            format!(
                "Searching handwriting · {} of {}",
                progress.scanned, progress.total
            )
        } else if count == 0 && picker.ink.busy() {
            "Searching handwriting…".into()
        } else if let Some(warning) = progress.warning {
            warning.into()
        } else if progress.partial {
            "Some pages couldn’t be searched.".into()
        } else if count == 0 {
            "Esc   Close".into()
        } else {
            let folder = picker
                .selection()
                .and_then(|t| picker.document(t))
                .is_some_and(|d| d.kind == "folder");
            match (cfg!(windows), folder) {
                (true, true) => "Shift+Enter   Show in folder",
                (true, false) => "Shift+Enter   Show in folder     Ctrl+Enter   New window",
                (false, true) => "⇧↩   Show in folder",
                (false, false) => "⇧↩   Show in folder     ⌘↩   New window",
            }
            .into()
        };
        row()
            .mt(px(4.))
            .h(px(30.))
            .flex_shrink_0()
            .line_height(px(16.))
            .border_t_1()
            .border_color(rgb(p.line))
            .pt(px(5.))
            .px(px(7.))
            .gap(px(12.))
            .child(label(summary, p).flex_shrink_0())
            .child(filler())
            .child(label(status, p).truncate().min_w_0())
            .when(progress.partial && progress.done, |r| {
                r.child(
                    focusable(button("retry-ink", "Retry", false, p).h(px(23.)), p).on_click(
                        cx.listener(|s, _, w, cx| {
                            if let Some(Overlay::QuickOpen(picker)) = &mut s.overlay {
                                picker.ink = InkSearch::default();
                                picker.update_ink(&s.library, &s.session, cx);
                                picker.merge();
                                w.focus(&s.value.focus_handle(cx), cx);
                                cx.notify();
                            }
                        }),
                    ),
                )
            })
    }
}
