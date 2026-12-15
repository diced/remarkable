use super::*;

fn targets(docs: &[Document]) -> impl Iterator<Item = (&str, u64)> {
    docs.iter()
        .filter(|doc| handwriting::searchable(doc))
        .map(|doc| (doc.id.as_str(), doc.content_revision))
}

impl QuickOpen {
    pub(in crate::workspace) fn sync_ink(
        &mut self,
        v: &LibraryView,
        session: &Entity<Session>,
        input: &str,
        cx: &mut Cx,
    ) {
        let Some(ink) = &mut self.ink else { return };
        if !Arc::ptr_eq(&self.docs, &v.docs) {
            if !targets(&self.docs).eq(targets(&v.docs)) {
                *ink = InkSearch::default();
                self.cursor = None;
            }
            self.docs = v.docs.clone();
        }
        let query = input.trim();
        if query != self.query {
            self.cursor = None;
            self.scroll = UniformListScrollHandle::new();
            self.query = query.to_string();
        }
        self.too_long = query.len() > 1024;
        if query.is_empty() || self.too_long {
            self.pending_rows = 0;
        }
        ink.update(
            query,
            session,
            || {
                let books = v
                    .index
                    .by_name
                    .iter()
                    .map(|&i| &v.docs[i])
                    .filter(|doc| handwriting::searchable(doc))
                    .map(|doc| handwriting::Target {
                        id: doc.id.as_str().into(),
                        revision: doc.content_revision,
                        open: None,
                    })
                    .collect();
                handwriting::Scope::Library(books)
            },
            Workspace::handwriting_results,
            cx,
        );
    }

    fn document_for(&self, hit: &handwriting::Hit) -> Option<&Document> {
        let i = self
            .docs
            .binary_search_by(|d| d.id.as_str().cmp(&hit.book))
            .ok()?;
        let doc = &self.docs[i];
        (handwriting::searchable(doc) && doc.content_revision == hit.revision).then_some(doc)
    }
}

impl Workspace {
    pub(in crate::workspace) fn find_handwriting(&mut self, w: &mut Window, cx: &mut Cx) {
        if !self.can_quick_open() {
            return;
        }
        let query = if let Some(r) = &self.reader {
            r.find
                .as_ref()
                .map(|find| find.field.read(cx).value())
                .unwrap_or("")
        } else {
            self.search.read(cx).value()
        }
        .to_owned();
        self.open_ink_search(query, w, cx);
    }

    pub(super) fn set_search_scope(&mut self, handwriting: bool, w: &mut Window, cx: &mut Cx) {
        let Some(Overlay::QuickOpen(picker)) = &mut self.overlay else {
            return;
        };
        if picker.ink.is_some() == handwriting {
            w.focus(&self.value.focus_handle(cx), cx);
            return;
        }
        let input = self.value.read(cx).value().to_owned();
        picker.cursor = None;
        picker.scroll = UniformListScrollHandle::new();
        picker.query.clear();
        picker.pending_rows = 0;
        picker.hits.clear();
        let placeholder = if picker.ink.take().is_some() {
            picker.search(&self.library, &input, &self.session.read(cx).prefs.recents);
            "Search files and folders…"
        } else {
            picker.ink = Some(InkSearch::default());
            picker.sync_ink(&self.library, &self.session, &input, cx);
            INK_HINT
        };
        self.search_page_ink(cx);
        self.value
            .update(cx, |field, cx| field.placeholder(placeholder, cx));
        w.focus(&self.value.focus_handle(cx), cx);
        cx.notify();
    }

    fn handwriting_results(&mut self, progress: handwriting::Progress, cx: &mut Cx) {
        let Some(Overlay::QuickOpen(picker)) = &mut self.overlay else {
            return;
        };
        let Some(ink) = &mut picker.ink else {
            return;
        };
        if progress.query != ink.progress.query {
            return;
        }
        if ink.progress.hits.is_empty() && !progress.hits.is_empty() {
            picker.cursor = Some(0);
            picker.scroll.scroll_to_item(0, ScrollStrategy::Top);
        }
        // Keep the sheet steady between editing the query and receiving the
        // first fresh results. Old matches must never be selectable.
        picker.pending_rows = progress.hits.len().min(INK_ROWS);
        ink.progress = progress;
        cx.notify();
    }

    pub(super) fn open_ink_result(
        &mut self,
        hit: &Arc<handwriting::Hit>,
        w: &mut Window,
        cx: &mut Cx,
    ) {
        let Some(Overlay::QuickOpen(picker)) = &self.overlay else {
            return;
        };
        if picker.ink.is_none() || picker.document_for(hit).is_none() {
            return;
        }
        self.dismiss(w, cx);
        let current = self
            .session
            .read(cx)
            .library()
            .and_then(|l| l.find(&hit.book));
        if !current
            .is_some_and(|d| handwriting::searchable(d) && d.content_revision == hit.revision)
        {
            self.error = Some("The document changed. Search again for the current page.".into());
            return;
        }
        w.focus(&self.focus, cx);
        self.open_handwriting(hit.clone(), cx);
    }

    pub(super) fn ink_results(
        &self,
        picker: &QuickOpen,
        progress: &handwriting::Progress,
        cx: &mut Cx,
    ) -> Div {
        let p = self.palette;
        let count = progress.hits.len();
        if picker.query.is_empty() {
            return search_hint().child(label(
                "Search runs on this device. Files download as needed.",
                p,
            ));
        }
        if picker.too_long {
            return search_hint().child(label("Try a shorter search", p));
        }
        let status = if !progress.done {
            if progress.total > 0 {
                format!(
                    "Searching document {} of {}",
                    progress.scanned + 1,
                    progress.total
                )
            } else {
                "Searching…".into()
            }
        } else if let Some(warning) = progress.warning {
            warning.into()
        } else if progress.partial {
            "Some pages couldn’t be searched.".into()
        } else if progress.total == 0 {
            "No synced notebooks or PDFs yet".into()
        } else if count == 0 {
            "No matching pages".into()
        } else if cfg!(windows) {
            "Enter   Open page".into()
        } else {
            "↩   Open page".into()
        };
        let matches = match count {
            1 => "1 page".into(),
            n if progress.limited => format!("First {n} pages"),
            n => format!("{n} pages"),
        };
        let footer = if count == 0 {
            search_hint()
        } else {
            result_footer(p)
                .child(label(matches, p).flex_shrink_0())
                .child(filler())
        }
        .child(label(status, p).truncate().min_w_0())
        .when(progress.partial && progress.done, |r| {
            r.child(
                focusable(button("retry-ink", "Retry", false, p).h(px(23.)), p).on_click(
                    cx.listener(|s, _, w, cx| {
                        if let Some(Overlay::QuickOpen(picker)) = &mut s.overlay {
                            picker.ink = Some(InkSearch::default());
                            picker.cursor = None;
                            let query = s.value.read(cx).value().to_owned();
                            picker.sync_ink(&s.library, &s.session, &query, cx);
                            w.focus(&s.value.focus_handle(cx), cx);
                            cx.notify();
                        }
                    }),
                ),
            )
        });
        if count == 0 {
            return footer.when(!progress.done && picker.pending_rows > 0, |r| {
                r.min_h(px(picker.pending_rows as f32 * INK_HEIGHT + 28.))
            });
        }
        let list = uniform_list(
            "ink-pages",
            count,
            cx.processor(|s, rows: std::ops::Range<usize>, _, cx| {
                let Some(Overlay::QuickOpen(picker)) = &s.overlay else {
                    return Vec::new();
                };
                rows.filter_map(|i| s.ink_row(picker, i, cx))
                    .collect::<Vec<_>>()
            }),
        );
        column()
            .child(
                scroll_list("ink-results", list, &picker.scroll, p)
                    .h(px(count.min(INK_ROWS) as f32 * INK_HEIGHT)),
            )
            .child(footer)
    }

    fn ink_row(&self, picker: &QuickOpen, i: usize, cx: &Cx) -> Option<Stateful<Div>> {
        let p = self.palette;
        let results = &picker.ink.as_ref()?.progress;
        let hit = results.hits.get(i)?.clone();
        let doc = picker.document_for(&hit)?;
        let active = picker.cursor == Some(i);
        let name = path(doc);
        let suffix = if hit.approximate {
            " · Possible match"
        } else {
            ""
        };
        let page = format!("Page {}{suffix}", hit.page + 1);
        Some(
            row()
                .id(("ink-row", i))
                .role(Role::ListBoxOption)
                .aria_label(format!("{name}, {page}, {}", hit.excerpt.text))
                .aria_selected(active)
                .aria_position_in_set(i + 1)
                .aria_size_of_set(results.hits.len())
                .w_full()
                .h(px(INK_HEIGHT))
                .pl(px(8.))
                .pr(px(14.))
                .gap(px(8.))
                .rounded(px(5.))
                .cursor_pointer()
                .when(active, |s| s.bg(rgb(p.selection)))
                .when(!active, |s| s.hover(move |s| s.bg(rgb(p.hover))))
                .child(icon(
                    file_row::kind(doc).0,
                    16.,
                    if active { p.accent } else { p.muted },
                ))
                .child(
                    column()
                        .flex_1()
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
                                .child(label(page, p).flex_shrink_0()),
                        )
                        .child(
                            div()
                                .truncate()
                                .text_size(px(12.))
                                .child(ink::highlighted(&hit.excerpt, p)),
                        ),
                )
                .tooltip(move |_, cx| cx.new(|_| Tip(name.clone(), p)).into())
                .on_click(cx.listener(move |s, _, w, cx| {
                    if let Some(Overlay::QuickOpen(picker)) = &s.overlay
                        && let Some(ink) = &picker.ink
                        && ink
                            .progress
                            .hits
                            .get(i)
                            .is_some_and(|current| Arc::ptr_eq(current, &hit))
                    {
                        s.open_ink_result(&hit, w, cx);
                    }
                })),
        )
    }
}
