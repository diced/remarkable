use super::*;

impl Workspace {
    fn reader_navigation(&self, can_toggle: bool, rail: bool, cx: &mut Cx) -> Div {
        let p = self.palette;
        row()
            .gap(px(2.))
            .child(
                self.back_button("Back to files", cx)
                    .when(self.pending_output.is_none(), |b| focusable(b, p)),
            )
            .when(can_toggle, |s| {
                let label = if rail {
                    "Hide thumbnails"
                } else {
                    "Show thumbnails"
                };
                let toggle = glyph("thumbs", "Sidebar", label, p)
                    .aria_toggled(rail.into())
                    .when(rail, |b| b.bg(rgb(p.selection)));
                s.child(self.toolbar_button(toggle, true, cx, move |s, _, cx| {
                    if let Some(r) = s.reader.as_mut() {
                        r.find = None;
                        r.rail = !rail;
                        s.session.update(cx, |st, cx| {
                            st.prefs.thumbnails = r.rail;
                            st.save_settings(cx);
                        });
                        cx.notify();
                    }
                }))
            })
    }

    pub(in crate::workspace) fn can_go_to_page(&self) -> bool {
        self.progress.is_none()
            && self.overlay.is_none()
            && !self.editing
            && self.picker.is_none()
            && self
                .reader
                .as_ref()
                .is_some_and(|r| !r.doc.pages.is_empty())
    }

    fn page_controls(&self, page: usize, count: usize, cx: &Cx) -> Div {
        let p = self.palette;
        let counter = row()
            .id("page")
            .role(Role::Button)
            .aria_label(format!("Go to page. Page {} of {count}", page + 1))
            .tooltip(move |_, cx| {
                let shortcut = if cfg!(windows) { "Ctrl+G" } else { "⌘G" };
                cx.new(|_| Tip(format!("Go to page  {shortcut}"), p)).into()
            })
            .cursor_pointer()
            .h(px(28.))
            .rounded(px(5.))
            .hover(move |s| s.bg(rgb(p.hover)))
            .px(px(3.))
            .child(format!("{} / {count}", page + 1));
        row()
            .gap(px(2.))
            .child(self.toolbar_button(
                glyph("previous", "BackArrow", "Previous page", p),
                page > 0,
                cx,
                move |s, _, cx| s.go(page - 1, cx),
            ))
            .child(
                self.toolbar_button(counter, self.can_go_to_page(), cx, |s, w, cx| {
                    s.operation(Operation::Page, w, cx)
                }),
            )
            .child(self.toolbar_button(
                glyph("next", "ForwardArrow", "Next page", p),
                page + 1 < count,
                cx,
                move |s, _, cx| s.go(page + 1, cx),
            ))
            .child(separator(p))
    }

    fn zoom_controls(&self, scale: f32, cx: &Cx) -> Div {
        let p = self.palette;
        let zoom = if scale == -1. {
            "Width".into()
        } else if scale == 0. {
            "Fit".into()
        } else {
            format!("{:.0}%", scale.abs() * 100.)
        };
        let can_zoom_out = scale == 0. || scale.abs() > 0.25;
        let can_zoom_in = scale.abs() < 6.;
        let hint = if scale == 0. { "Fit width" } else { "Fit page" };
        let fit = row()
            .id("scale")
            .role(Role::Button)
            .aria_label(hint)
            .aria_value(zoom.clone())
            .tooltip(move |_, cx| cx.new(|_| Tip(hint.into(), p)).into())
            .justify_center()
            .w(px(48.))
            .h(px(28.))
            .rounded(px(5.))
            .hover(move |s| s.bg(rgb(p.hover)))
            .cursor_pointer()
            .child(zoom);
        let idle = self.progress.is_none();
        row()
            .gap(px(2.))
            .child(self.toolbar_button(
                glyph("minus", "Minus", "Zoom out", p),
                idle && can_zoom_out,
                cx,
                |s, _, cx| s.zoom(0.8, cx),
            ))
            .child(self.toolbar_button(fit, idle, cx, move |s, _, cx| {
                s.zoom(if scale == 0. { -1. } else { 0. }, cx);
            }))
            .child(self.toolbar_button(
                glyph("plus", "Plus", "Zoom in", p),
                idle && can_zoom_in,
                cx,
                |s, _, cx| s.zoom(1.25, cx),
            ))
    }

    pub(super) fn reader_bar(&self, w: &Window, rail: bool, cx: &mut Cx) -> Div {
        let p = self.palette;
        let r = self.reader.as_ref().unwrap();
        let page = r.page;
        let count = r.doc.pages.len();
        let full = w.is_fullscreen();
        let leading = self
            .reader_navigation(count > 1 && !r.quick, rail, cx)
            .when(count != 0 && !r.quick, |s| {
                s.child(self.bookmarks_button(r, cx))
            })
            .when(count != 0, |s| {
                let active = r.find.is_some();
                let label = if cfg!(windows) {
                    "Find in document  Ctrl+F"
                } else {
                    "Find in document  ⌘F"
                };
                let find = glyph("find", "Search", label, p)
                    .aria_toggled(active.into())
                    .when(active, |s| s.bg(rgb(p.selection)));
                s.child(self.toolbar_button(find, true, cx, move |s, w, cx| {
                    if active {
                        s.close_find(w, cx);
                    } else {
                        s.open_find(w, cx);
                    }
                }))
            });
        let updated = r.updated(self.session.read(cx));
        let actions = row()
            .gap(px(2.))
            .children(self.retry_detail(w, cx).map(|b| focusable(b, p)))
            .when_some(self.previews.warning(&r.doc, page), |s, warning| {
                s.child(page_warning(warning, p))
            })
            .when(updated, |s| {
                s.child(self.toolbar_button(
                    glyph(
                        "reload",
                        "Sync",
                        "New version available. Reload this document",
                        p,
                    ),
                    self.progress.is_none(),
                    cx,
                    |s, _, cx| {
                        if let Some(r) = &s.reader {
                            s.open_doc(r.id.clone(), r.quick, cx)
                        }
                    },
                ))
            })
            .when(count > 1, |a| a.child(self.page_controls(page, count, cx)))
            .when(count > 0, |a| {
                a.child(self.zoom_controls(r.zoom, cx))
                    .child(separator(p))
                    .child(self.pdf_tools_button(cx))
                    .child(self.copy_page_button(cx))
            })
            .child(self.toolbar_button(
                glyph("export", "Download", "Export", p),
                self.progress.is_none(),
                cx,
                Self::export,
            ))
            .child(self.toolbar_button(
                glyph(
                    "full",
                    if full { "Minimize" } else { "Maximize" },
                    if full {
                        "Exit full screen"
                    } else {
                        "Full screen"
                    },
                    p,
                ),
                true,
                cx,
                |_, w, _| w.toggle_fullscreen(),
            ));
        let name = if r.quick {
            format!("Preview  ·  {}", r.name)
        } else {
            r.name.clone()
        };
        self.bar(w, name, leading, actions)
    }
}
