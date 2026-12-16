use super::*;

impl Workspace {
    pub(in crate::workspace) fn files_view(&self, w: &mut Window, cx: &mut Cx) -> Div {
        let v = &self.library;
        let compact =
            f32::from(w.viewport_size().width) - (if v.hidden { 0. } else { v.width }) < 540.;
        let content = column()
            .flex_1()
            .h_full()
            .child(self.column_headers(compact, cx))
            .child(if v.rows.is_empty() {
                self.empty_library(cx).into_any_element()
            } else {
                self.file_list(compact, w, cx).into_any_element()
            })
            .when(v.selected.len() > 1, |s| s.child(self.selection_bar(cx)));
        column()
            .size_full()
            .child(self.library_toolbar(w, cx))
            .child(
                row()
                    .min_h_0()
                    .flex_1()
                    .when(!v.hidden, |body| body.child(self.sidebar(cx)))
                    .child(content),
            )
    }

    fn empty_library(&self, cx: &mut Cx) -> Div {
        let v = &self.library;
        let p = self.palette;
        let session = self.session.read(cx);
        let writable = session.writable() && !v.in_trash();
        let virtual_folder = v.virtual_folder();
        let filtered = v.location.filtered();
        let offline = v.location.id == OFFLINE;
        let unknown = offline && session.offline.revision().is_none();
        let checking = unknown && session.offline.checking();
        let retry = unknown && session.remember && !checking;
        let downloading = offline && !filtered && session.offline.downloading().is_some();
        let (shape, title) = if offline && !session.remember {
            ("Offline", "Choose “Keep me signed in” to use offline files")
        } else if downloading {
            ("Download", "Downloading for offline use…")
        } else if checking {
            ("Offline", "Checking offline files…")
        } else if unknown {
            ("CircleAlert", "Couldn’t check offline files")
        } else if filtered {
            ("Search", "No matching files")
        } else {
            match v.location.id.as_str() {
                FAVORITES => ("Star", "No favorites"),
                RECENT => ("Clock", "No recently opened files"),
                OFFLINE => ("Offline", "No files available offline"),
                TRASH => ("Bin", "Trash is empty"),
                "" => ("Library", "No files yet"),
                _ => ("Folder", "This folder is empty"),
            }
        };
        column()
            .justify_center()
            .items_center()
            .flex_1()
            .gap(px(9.))
            .child(icon(shape, 24., p.muted))
            .child(
                div()
                    .font_weight(FontWeight::MEDIUM)
                    .text_center()
                    .child(title),
            )
            .when(retry, |s| {
                s.child(
                    focusable(button("check-offline", "Try again", false, p), p).on_click(
                        cx.listener(|s, _, w, cx| {
                            w.focus(&s.focus, cx);
                            s.session.update(cx, |session, cx| {
                                session.check_cache(cx);
                                cx.notify();
                            });
                        }),
                    ),
                )
            })
            .when(offline && !filtered && !unknown && !downloading, |s| {
                let hint = if session.library().is_some_and(|lib| lib.offline) {
                    "Reconnect to download files."
                } else {
                    "Right-click a file and choose “Download for Offline Use”."
                };
                s.child(label(hint, p).text_center())
            })
            .when(
                !v.location.query.trim().is_empty() && self.can_quick_open(),
                |s| {
                    s.child(
                        focusable(
                            button("search-ink", "Search all files and handwriting", false, p),
                            p,
                        )
                        .on_click(cx.listener(|s, _, w, cx| s.quick_open(w, cx))),
                    )
                },
            )
            .when(filtered, |s| {
                s.child(
                    focusable(
                        button("clear-results", "Clear search and filters", false, p),
                        p,
                    )
                    .on_click(cx.listener(|s, _, w, cx| {
                        w.focus(&s.focus, cx);
                        s.visit(s.library.location.id.clone(), cx)
                    })),
                )
            })
            .when(!filtered && writable && !virtual_folder, |s| {
                s.child(
                    row()
                        .gap(px(7.))
                        .child(
                            focusable(button("empty-folder", "New folder", false, p), p).on_click(
                                cx.listener(|s, _, w, cx| s.operation(Operation::New, w, cx)),
                            ),
                        )
                        .child(
                            focusable(button("empty-import", "Import files…", true, p), p)
                                .on_click(cx.listener(|s, _, w, cx| s.import(w, cx))),
                        ),
                )
            })
            .when(!filtered && virtual_folder && !checking, |s| {
                s.child(
                    focusable(button("all-files", "Browse My files", false, p), p).on_click(
                        cx.listener(|s, _, w, cx| {
                            w.focus(&s.focus, cx);
                            s.visit(String::new(), cx)
                        }),
                    ),
                )
            })
    }

    fn file_list(&self, compact: bool, w: &mut Window, cx: &mut Cx) -> Stateful<Div> {
        let v = &self.library;
        let files = uniform_list(
            "files",
            v.rows.len(),
            cx.processor(move |s, range: std::ops::Range<usize>, w, cx| {
                let a11y = w.is_a11y_active();
                let today = chrono::Local::now().date_naive();
                range
                    .map(|index| s.file_row(index, compact, a11y, today, cx))
                    .collect()
            }),
        );
        scroll_list("file-scroll", files, &v.location.scroll, self.palette)
            .id("file-list")
            .role(Role::ListBox)
            .aria_label(v.title.clone())
            .flex_1()
            .when(w.is_a11y_active(), |r| {
                // GPUI's default accessible click targets the center, which can be an unrelated file.
                let focus = self.focus.clone();
                r.on_a11y_action(AccessibleAction::Click, move |_, w, cx| w.focus(&focus, cx))
            })
            .on_click(cx.listener(|s, _, w, cx| {
                w.focus(&s.focus, cx);
                if !s.library.selected.is_empty() {
                    s.cancel_library_open();
                    s.library.clear_selection();
                    cx.notify();
                }
            }))
    }

    fn selection_bar(&self, cx: &mut Cx) -> Div {
        let p = self.palette;
        let v = &self.library;
        let action = |title: &'static str, op, cx: &mut Cx| {
            focusable(button(title, title, false, p), p)
                .h(px(24.))
                .text_size(px(12.))
                .when(op == Operation::Trash, |s| s.text_color(rgb(p.warning)))
                .on_click(cx.listener(move |s, _, w, cx| s.operation(op, w, cx)))
        };
        row()
            .h(px(SELECTION_HEIGHT))
            .flex_shrink_0()
            .px(px(10.))
            .gap(px(6.))
            .border_t_1()
            .border_color(rgb(p.line))
            .bg(rgb(p.panel))
            .child(label(format!("{} selected", v.selected.len()), p))
            .child(filler())
            .when(self.session.read(cx).writable(), |s| {
                if v.in_trash() {
                    s.when(!v.has_inherited_trash(), |s| {
                        s.child(action("Restore…", Operation::Restore, cx))
                    })
                } else {
                    s.child(action("Move…", Operation::Move, cx)).child(action(
                        "Move to Trash…",
                        Operation::Trash,
                        cx,
                    ))
                }
            })
            .child(
                focusable(
                    glyph("deselect", "X", "Clear selection", p).size(px(24.)),
                    p,
                )
                .on_click(cx.listener(|s, _, w, cx| {
                    w.focus(&s.focus, cx);
                    s.library.clear_selection();
                    cx.notify();
                })),
            )
    }
}
