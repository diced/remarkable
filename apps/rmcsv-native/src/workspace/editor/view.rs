//! Editor toolbar, sidebar and empty state.
use super::*;
use panel::pair;

impl Editor {
    pub(in crate::workspace) fn reveal_control(&self, w: &Window, cx: &App) {
        if let Some(index) = self
            .sidebar_groups
            .iter()
            .position(|group| group.contains_focused(w, cx))
        {
            self.sidebar.scroll_to_item(index);
        }
    }
}

impl Workspace {
    pub(in crate::workspace) fn tools(&mut self, w: &mut Window, cx: &mut Cx) -> Div {
        if let Some(editor) = &mut self.editor
            && editor.panel == Panel::Library
        {
            editor.library.refresh(&self.library.index, cx);
        }
        let editor = self.editor.as_ref().expect("active PDF draft");
        let count = editor.draft.pages.len();
        let selected = editor.draft.selected.len();
        let idle = self.progress.is_none() && self.pending_output.is_none();
        let bar = self.editor_bar(w, editor, idle, cx);
        let sidebar = self.editor_sidebar(editor, cx);
        let body = if count == 0 {
            self.empty_draft(idle, cx).into_any_element()
        } else {
            self.sheet_grid(w, cx)
        };
        column()
            .size_full()
            .child(bar)
            .child(self.editor_tabs(count, selected, cx))
            .child(row().flex_1().min_h_0().child(sidebar).child(body))
    }

    fn editor_bar(&self, w: &Window, editor: &Editor, idle: bool, cx: &mut Cx) -> Div {
        let p = self.palette;
        let session = self.session.read(cx);
        let writable = session.writable() && !self.library.in_trash();
        let syncing = session.status.as_ref().filter(|_| session.saving());
        let count = editor.draft.pages.len();
        let pending_crop = editor.pending_crop();
        let invalid_crop = pending_crop && editor.crop_input.is_err();
        let mut actions = row().gap(px(3.));
        for (id, shape, action, enabled) in [
            (
                "Undo",
                "ArrowUndo",
                Edit::Undo,
                idle && (!editor.undo.is_empty() || pending_crop),
            ),
            (
                "Redo",
                "ArrowRedo",
                Edit::Redo,
                idle && !pending_crop && !editor.redo.is_empty(),
            ),
        ] {
            actions = actions.child(
                glyph(id, shape, id, p)
                    .when(!enabled, |s| s.cursor_default().opacity(0.4))
                    .when(enabled, |s| {
                        focusable(s, p).on_click(cx.listener(move |s, _, w, cx| {
                            w.focus(&s.focus, cx);
                            s.edit(action, cx)
                        }))
                    }),
            );
        }
        let active = count > 0 && idle && !invalid_crop;
        let completed = self
            .completed
            .as_ref()
            .map(|(out, _)| *out)
            .filter(|_| !pending_crop);
        let saved = completed == Some(Completed::SavedPdf(editor.draft.version));
        let queued = completed == Some(Completed::QueuedPdf(editor.draft.version));
        let send_label: SharedString =
            if matches!(self.pending_output, Some(output::PendingOutput::Upload(_))) {
                "Preparing…".into()
            } else if queued {
                "Queued".into()
            } else if let Some(status) = syncing {
                status.clone().into()
            } else {
                "Send copy".into()
            };
        actions = actions
            .child(separator(p))
            .child(
                button("local", "Add PDFs…", false, p)
                    .when(!idle || invalid_crop, |s| s.cursor_default().opacity(0.45))
                    .when(idle && !invalid_crop, |s| {
                        focusable(s, p).on_click(cx.listener(|s, _, w, cx| s.pick_pdfs(w, cx)))
                    }),
            )
            .child(
                button(
                    "save",
                    if matches!(self.pending_output, Some(output::PendingOutput::File(_))) {
                        "Saving…"
                    } else if saved {
                        "Saved"
                    } else {
                        "Save PDF…"
                    },
                    false,
                    p,
                )
                .min_w(px(91.))
                .when(!active, |s| s.cursor_default().opacity(0.45))
                .when(active, |s| {
                    focusable(s, p).on_click(cx.listener(|s, _, _, cx| s.save_pdf(false, cx)))
                }),
            )
            .child(
                button("send", send_label.clone(), true, p)
                    .min_w(px(88.))
                    .max_w(px(180.))
                    .truncate()
                    .when(send_label.len() > 20, |s| {
                        s.tooltip(move |_, cx| cx.new(|_| Tip(send_label.to_string(), p)).into())
                    })
                    .when(!(active && writable) || queued, |s| {
                        s.cursor_default().opacity(0.65)
                    })
                    .when(active && writable && !queued, |s| {
                        focusable(s, p).on_click(cx.listener(|s, _, _, cx| s.save_pdf(true, cx)))
                    }),
            );
        self.bar(
            w,
            "PDF tools".into(),
            self.back_button(
                if self.picker.is_some() {
                    "Back to export"
                } else if self.reader.is_some() {
                    "Back to document"
                } else {
                    "Back to files"
                },
                cx,
            ),
            actions,
        )
    }

    fn editor_tabs(&self, count: usize, selected: usize, cx: &mut Cx) -> Div {
        let p = self.palette;
        let mut tabs = row()
            .h(px(36.))
            .flex_shrink_0()
            .px(px(8.))
            .border_b_1()
            .border_color(rgb(p.line));
        for (title, panel) in [
            ("Arrange", Panel::Arrange),
            ("Crop", Panel::Crop),
            ("Notes", Panel::Notes),
            ("Interleave", Panel::Interleave),
            ("Annotated", Panel::Marked),
            ("Library", Panel::Library),
        ] {
            tabs = tabs.child(self.edit_control(
                title,
                Edit::Panel(panel),
                count > 0 || matches!(panel, Panel::Library | Panel::Arrange),
                cx,
            ));
        }
        tabs.child(filler()).child(label(
            format!(
                "{selected} selected · {count} {}",
                if count == 1 { "page" } else { "pages" }
            ),
            p,
        ))
    }

    fn editor_sidebar(&self, editor: &Editor, cx: &mut Cx) -> Stateful<Div> {
        let p = self.palette;
        let count = editor.draft.pages.len();
        let selected = editor.draft.selected.len();
        let [selection, tools, footer] = &editor.sidebar_groups;
        let selection = column()
            .gap(px(5.))
            .flex_shrink_0()
            .track_focus(selection)
            .child(label("Output name", p))
            .child(editor.name.clone())
            .when(count > 0 && editor.panel != Panel::Library, |bar| {
                bar.child(pair(
                    self.edit_control("Select all", Edit::SelectAll, selected < count, cx),
                    self.edit_control("Clear", Edit::Clear, selected > 0, cx),
                ))
                .child(pair(
                    self.edit_control(
                        "Keep only",
                        Edit::Keep,
                        selected > 0 && selected < count,
                        cx,
                    ),
                    self.edit_control("Remove", Edit::Remove, selected > 0, cx),
                ))
            });
        let tools = column()
            .gap(px(5.))
            .flex_shrink_0()
            .track_focus(tools)
            .when(count > 0 || editor.panel == Panel::Library, |bar| {
                bar.child(div().h(px(1.)).bg(rgb(p.line)).flex_shrink_0())
                    .child(self.editor_panel(cx).flex_shrink_0())
            });
        let footer = column()
            .gap(px(5.))
            .flex_grow(1.)
            .flex_shrink_0()
            .track_focus(footer)
            .when_some(
                self.reader.as_ref().filter(|r| !r.doc.pages.is_empty()),
                |s, r| {
                    s.child(div().h(px(1.)).bg(rgb(p.line)).flex_shrink_0())
                        .child(label(format!("Add from {}", r.name), p).truncate())
                        .child(pair(
                            self.edit_control(
                                if self.picker.is_some() {
                                    "Selected"
                                } else {
                                    "This page"
                                },
                                Edit::AddReader(true),
                                true,
                                cx,
                            ),
                            self.edit_control("All pages", Edit::AddReader(false), true, cx),
                        ))
                },
            )
            .child(div().flex_1())
            .when_some(editor.warning.clone(), |s, msg| {
                s.child(label(msg, p).flex_shrink_0().text_color(rgb(p.warning)))
            })
            .child(
                focusable(row().id("discard-draft"), p)
                    .role(Role::Button)
                    .aria_label("Discard draft")
                    .h(px(27.))
                    .px(px(8.))
                    .flex_shrink_0()
                    .text_size(px(12.))
                    .text_color(rgb(p.warning))
                    .rounded(px(5.))
                    .cursor_pointer()
                    .hover(move |s| s.bg(rgb(p.hover)))
                    .on_click(cx.listener(|s, _, w, cx| s.request_exit(Exit::DiscardDraft, w, cx)))
                    .child("Discard draft…"),
            );
        column()
            .id("sheet-tools")
            .w(px(panel::SIDEBAR))
            .h_full()
            .flex_shrink_0()
            .bg(rgb(p.panel))
            .border_r_1()
            .border_color(rgb(p.line))
            .p(px(10.))
            .gap(px(5.))
            .overflow_y_scroll()
            .track_scroll(&editor.sidebar)
            .child(selection)
            .child(tools)
            .child(footer)
    }

    fn empty_draft(&self, idle: bool, cx: &mut Cx) -> Div {
        let p = self.palette;
        column()
            .size_full()
            .flex_1()
            .bg(rgb(p.canvas))
            .items_center()
            .justify_center()
            .gap(px(9.))
            .child(icon("Sheets", 28., p.muted))
            .child("Drop PDFs here")
            .child(
                row()
                    .gap(px(7.))
                    .child(
                        button("empty-add", "Add PDFs…", true, p)
                            .when(idle, |b| {
                                focusable(b, p)
                                    .on_click(cx.listener(|s, _, w, cx| s.pick_pdfs(w, cx)))
                            })
                            .when(!idle, |b| b.cursor_default().opacity(0.45)),
                    )
                    .child(self.edit_control(
                        "Choose from library",
                        Edit::Panel(Panel::Library),
                        true,
                        cx,
                    )),
            )
    }
}
