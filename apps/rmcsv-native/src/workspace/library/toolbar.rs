use super::*;

fn activity(state: &Session) -> String {
    if let Some(work) = &state.status {
        work.clone()
    } else if let Some(lib) = state.library() {
        if lib.offline {
            "Offline".into()
        } else if !lib.writable {
            "Read only".into()
        } else if lib.issues.len() == 1 {
            "1 issue".into()
        } else if !lib.issues.is_empty() {
            format!("{} issues", lib.issues.len())
        } else if lib.pending_count > 0 {
            format!("{} pending", lib.pending_count)
        } else {
            String::new()
        }
    } else {
        String::new()
    }
}

impl Workspace {
    fn library_navigation(&self, cx: &mut Cx) -> Div {
        let v = &self.library;
        let p = self.palette;
        let history = |forward: bool| {
            let (id, icon, label, stack) = if forward {
                ("forward", "ForwardArrow", "Forward", &v.forward)
            } else {
                ("back", "BackArrow", "Back", &v.history)
            };
            self.toolbar_button(
                glyph(id, icon, label, p),
                !stack.is_empty(),
                cx,
                move |s, w, cx| {
                    w.focus(&s.focus, cx);
                    s.history(forward, cx)
                },
            )
        };
        let side = glyph(
            "side",
            "Sidebar",
            if v.hidden {
                "Show sidebar"
            } else {
                "Hide sidebar"
            },
            p,
        )
        .aria_toggled((!v.hidden).into());
        row()
            .gap(px(1.))
            .child(self.toolbar_button(side, true, cx, |s, _, cx| {
                s.library.hidden = !s.library.hidden;
                cx.notify()
            }))
            .child(history(false))
            .child(history(true))
            .when(v.index.folder_index.contains_key(&v.location.id), |r| {
                let hint = format!("Up one level from {}", v.title);
                r.child(self.toolbar_button(
                    glyph("parent", "ArrowUp", hint, p),
                    true,
                    cx,
                    |s, w, cx| {
                        w.focus(&s.focus, cx);
                        s.reveal_in_parent(s.library.location.id.clone(), cx);
                    },
                ))
            })
    }

    fn library_actions(&self, w: &Window, cx: &mut Cx) -> Div {
        let p = self.palette;
        let v = &self.library;
        let state = self.session.read(cx);
        let virtual_folder = v.virtual_folder();
        let info = activity(state);
        let busy = state.status.is_some();
        let retry = !busy && !state.verified_online();
        let show_import = !v.in_trash() && state.verified_online();
        let refresh = if retry {
            format!("{info}. Retry sync")
        } else if cfg!(windows) {
            "Refresh library  Ctrl+R".into()
        } else {
            "Refresh library  ⌘R".into()
        };
        let narrow_title = w.viewport_size().width
            < px(if cfg!(windows) && !w.is_fullscreen() {
                850.
            } else {
                780.
            });
        row()
            .gap(px(3.))
            .when(!retry && !info.is_empty(), |r| {
                let hint = format!("{info}. Open settings");
                r.child(
                    self.toolbar_button(
                        label(info.clone(), p)
                            .max_w(px(if narrow_title { 116. } else { 160. }))
                            .truncate()
                            .id("activity")
                            .role(Role::Button)
                            .aria_label(hint.clone())
                            .tooltip(move |_, cx| cx.new(|_| Tip(hint.clone(), p)).into())
                            .cursor_pointer()
                            .hover(move |s| s.text_color(rgb(p.text))),
                        true,
                        cx,
                        Self::settings,
                    ),
                )
            })
            .child(self.toolbar_button(
                glyph(
                    "quick-open",
                    "QuickOpen",
                    if cfg!(windows) {
                        "Quick Open  Ctrl+K"
                    } else {
                        "Quick Open  ⌘K"
                    },
                    p,
                ),
                self.can_quick_open(),
                cx,
                Self::quick_open,
            ))
            .child(self.pdf_tools_button(cx))
            .child(self.toolbar_button(
                glyph("sync", "Sync", refresh, p).when(retry, |b| {
                    b.w_auto().px(px(6.)).gap(px(5.)).child(label(info, p))
                }),
                !busy,
                cx,
                |s, _, cx| s.refresh(cx),
            ))
            .when(show_import, |r| {
                let (new, upload) = if virtual_folder {
                    ("New folder in My files", "Import into My files")
                } else {
                    ("New folder", "Import files")
                };
                r.child(self.toolbar_button(
                    glyph("new", "FolderPlus", new, p),
                    !busy,
                    cx,
                    |s, w, cx| s.operation(Operation::New, w, cx),
                ))
                .child(self.toolbar_button(
                    glyph("upload", "Upload", upload, p),
                    !busy,
                    cx,
                    Self::import,
                ))
            })
            .child(
                row()
                    .w(px(if narrow_title { 132. } else { 174. }))
                    .relative()
                    .mx(px(4.))
                    .child(div().flex_1().min_w_0().child(self.search.clone()))
                    .when(!v.location.query.is_empty(), |r| {
                        r.child(
                            focusable(
                                glyph("clear-query", "X", "Clear search", p).size(px(23.)),
                                p,
                            )
                            .on_click(cx.listener(|s, _, w, cx| {
                                s.search.update(cx, |field, cx| field.set("", cx));
                                s.change_search(String::new(), cx);
                                w.focus(&s.search.focus_handle(cx), cx)
                            })),
                        )
                    }),
            )
            .child(self.toolbar_button(
                glyph("settings", "Settings", "Settings and sync issues", p),
                true,
                cx,
                Self::settings,
            ))
    }

    pub(super) fn library_toolbar(&self, w: &Window, cx: &mut Cx) -> Div {
        let v = &self.library;
        let title = v
            .index
            .folder_index
            .get(&v.location.id)
            .map(|&i| &v.docs[i].title)
            .unwrap_or(&v.title);
        self.bar(
            w,
            title.clone(),
            self.library_navigation(cx),
            self.library_actions(w, cx),
        )
    }
}
