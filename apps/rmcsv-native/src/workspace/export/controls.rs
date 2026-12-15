use super::*;

use super::toolbar::option;
const FOOTER: f32 = 46.;
pub(super) const CHROME: f32 = 40. + toolbar::HEIGHT + FOOTER;

impl Picker {
    fn status(&self) -> String {
        if self.whole() {
            return "Entire document".into();
        }
        let total = self.doc.pages.len();
        let selection = match &self.selection {
            Ok(selection) => selection,
            Err(issue) => return issue.message(total),
        };
        let n = selection.len();
        if n == 0 {
            return if self.preset == Preset::Annotated {
                "No annotated pages".into()
            } else {
                "Select pages or enter a range".into()
            };
        }
        let zip = n > 1 && matches!(self.formats[self.format].0, Format::Png | Format::Svg);
        format!("{n} of {total} selected{}", if zip { " · ZIP" } else { "" })
    }
}

impl Workspace {
    fn export_footer(&self, w: &Window, cx: &mut Cx) -> Div {
        let picker = self.picker.as_ref().unwrap();
        let p = self.palette;
        let enabled = self.progress.is_some()
            || (self.pending_output.is_none() && (picker.whole() || picker.count() > 0));
        let whole = picker.whole();
        let reviewing = picker.review.is_some();
        let busy = self.progress.is_some();
        let hint = w.viewport_size().width >= px(880.)
            && !whole
            && !reviewing
            && enabled
            && picker.doc.pages.len() > 1;
        row()
            .w_full()
            .flex_shrink_0()
            .h(px(FOOTER))
            .px(px(12.))
            .gap(px(10.))
            .bg(rgb(p.panel))
            .border_t_1()
            .border_color(rgb(p.line))
            .child(
                div()
                    .text_color(rgb(if !whole && picker.selection.is_err() {
                        p.warning
                    } else {
                        p.text
                    }))
                    .text_size(px(12.))
                    .font_weight(FontWeight::MEDIUM)
                    .child(picker.status()),
            )
            .when(
                !busy && !whole && picker.count() > 0 && picker.doc.pages.len() > 1,
                |s| {
                    s.child(
                        option(
                            if reviewing {
                                "Show all"
                            } else {
                                "Selected only"
                            },
                            reviewing,
                            p,
                        )
                        .border_1()
                        .border_color(rgb(if reviewing { p.accent } else { p.line }))
                        .when(!reviewing, |s| s.bg(rgb(p.bg)))
                        .on_click(cx.listener(|s, _, w, cx| {
                            if let Some(picker) = &mut s.picker {
                                picker.toggle_review()
                            }
                            w.focus(&s.focus, cx);
                            cx.notify()
                        })),
                    )
                },
            )
            .child(filler())
            .when(picker.saved, |s| {
                s.child(
                    row()
                        .gap(px(4.))
                        .child(icon("Check", 14., p.accent))
                        .child(label("Saved", p)),
                )
            })
            .when(hint && !picker.saved && !busy, |s| {
                s.child(label("Shift-click to select a range", p))
            })
            .when_some(self.progress.as_ref(), |s, status| {
                s.child(label(status.clone(), p))
            })
            .child(self.format_button(picker, cx))
            .child(
                button(
                    "save-export",
                    if busy {
                        "Cancel"
                    } else if self.pending_output.is_some() {
                        "Saving…"
                    } else {
                        "Export…"
                    },
                    true,
                    p,
                )
                .w(px(90.))
                .when(!enabled, |s| s.opacity(0.45).cursor_default())
                .when(enabled, |s| {
                    focusable(s, p).on_click(cx.listener(move |s, _, w, cx| {
                        if busy {
                            s.cancel();
                            cx.notify();
                            return;
                        }
                        s.run_export(w, cx)
                    }))
                }),
            )
    }

    pub(in crate::workspace) fn export_view(&mut self, w: &mut Window, cx: &mut Cx) -> Div {
        let p = self.palette;
        let picker = self.picker.as_ref().unwrap();
        let whole = picker.whole();
        let back = if picker.from_library {
            "Back to files"
        } else {
            "Back to document"
        };
        let mut actions = row().gap(px(3.));
        if !whole {
            for (shape, hint, redo) in [
                ("ArrowUndo", "Undo selection", false),
                ("ArrowRedo", "Redo selection", true),
            ] {
                let enabled = picker.can_restore(redo)
                    && self.progress.is_none()
                    && self.pending_output.is_none();
                actions = actions.child(
                    self.toolbar_button(
                        glyph(shape, shape, hint, p),
                        enabled,
                        cx,
                        move |s, w, cx| s.restore_selection(redo, w, cx),
                    )
                    .when(enabled, |button| button.tab_index(2)),
                );
            }
            actions = actions.child(separator(p));
            for (id, shape, hint, enabled, factor) in [
                (
                    "smaller",
                    "Minus",
                    "Smaller previews",
                    picker.scale > 0,
                    0.8,
                ),
                (
                    "larger",
                    "Plus",
                    "Larger previews",
                    picker.can_enlarge(),
                    1.25,
                ),
            ] {
                actions = actions.child(
                    glyph(id, shape, hint, p)
                        .when(!enabled, |s| s.opacity(0.38))
                        .when(enabled, |s| {
                            focusable(s, p).tab_index(2).on_click(cx.listener(
                                move |s, _, w, cx| {
                                    w.focus(&s.focus, cx);
                                    s.zoom(factor, cx)
                                },
                            ))
                        }),
                );
            }
            let resume = self.editor.is_some();
            let enabled = self.can_edit_selection();
            let title = if resume {
                "Resume draft"
            } else {
                "Edit selected"
            };
            actions = actions
                .child(separator(p))
                .child(self.copy_page_button(cx))
                .child(
                    button("tools", title, false, p)
                        .when(!enabled, |s| s.opacity(0.38))
                        .when(enabled, |s| {
                            focusable(s, p)
                                .tab_index(2)
                                .on_click(cx.listener(|s, _, w, cx| {
                                    if s.can_edit_selection() {
                                        w.focus(&s.focus, cx);
                                        s.start_tools(cx);
                                    }
                                }))
                        }),
                );
        }
        let reader = self.reader.as_ref().unwrap();
        let name = &reader.name;
        let mut page = column().size_full().relative().child(self.bar(
            w,
            match &picker.search_warning {
                Some(warning) if !whole => format!("Partial search results  ·  {warning}  {name}"),
                _ => format!("Export  ·  {name}"),
            },
            self.back_button(back, cx),
            actions,
        ));
        if whole {
            let (kind, format) = picker.formats[picker.format];
            let session = self.session.read(cx);
            let notice = if kind != Format::Rmdoc {
                None
            } else if reader.updated(session) {
                Some("A newer version is available. Choose which version to save when you export.")
            } else if session
                .library()
                .and_then(|lib| lib.find(&reader.id))
                .is_some_and(|item| item.pending && item.content_revision != 0)
            {
                Some("This archive includes synced changes only.")
            } else {
                None
            };
            page = page.child(
                column()
                    .flex_1()
                    .justify_center()
                    .items_center()
                    .gap(px(7.))
                    .bg(rgb(p.canvas))
                    .child(icon("FileText", 42., p.muted))
                    .child(
                        div()
                            .max_w(px(540.))
                            .truncate()
                            .font_weight(FontWeight::SEMIBOLD)
                            .child(name.clone()),
                    )
                    .child(label(format!("{format} · All pages"), p))
                    .when_some(notice, |s, message| {
                        s.child(
                            label(message, p)
                                .id("archive-notice")
                                .role(Role::Note)
                                .aria_label(message)
                                .text_color(rgb(p.warning)),
                        )
                    }),
            );
        } else {
            page = page
                .child(self.export_toolbar(w, cx))
                .child(self.page_grid(w, cx));
        }
        page.child(self.export_footer(w, cx))
            .when_some(self.picker.as_ref().and_then(|p| p.menu), |s, i| {
                s.child(self.format_popup(i, cx))
            })
            .when(self.progress.is_some(), |s| {
                s.child(div().absolute().inset_0().bottom(px(FOOTER)).occlude())
                    .child(
                        div()
                            .absolute()
                            .bottom_0()
                            .left_0()
                            .right(px(108.))
                            .h(px(FOOTER))
                            .occlude(),
                    )
            })
    }
}
