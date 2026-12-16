use super::*;

impl Workspace {
    pub(super) fn dismiss_error(&mut self, cx: &mut Cx) {
        if self.error.take().is_none() {
            self.session.update(cx, |st, cx| {
                st.dismiss_notice();
                cx.notify();
            });
        }
        cx.notify();
    }

    pub(super) fn notice(&self, cx: &mut Cx) -> Option<Div> {
        let p = self.palette;
        let signed_in = self.signed_in;
        let picking = self.picking();
        let state = self.session.read(cx);
        let error = self.error.as_deref().or_else(|| state.notice());
        let failed = error.is_some();
        let waiting = !failed && self.pending_exit.is_some();
        if !signed_in && !waiting {
            return None;
        }
        let can_refresh =
            failed && self.error.is_none() && state.status.is_none() && !state.verified_online();
        let (text, action) = if let Some(error) = error {
            (error.to_owned(), "Dismiss")
        } else if waiting {
            let status = state.status.as_deref().unwrap_or("Saving…");
            (format!("{status}  Will close when finished."), "Keep open")
        } else if !picking {
            (self.progress.clone()?, "Cancel")
        } else {
            return None;
        };
        let close = focusable(glyph("dismiss", "X", action, p), p).on_click(cx.listener(
            move |s, _, _, cx| {
                if failed {
                    return s.dismiss_error(cx);
                }
                if waiting {
                    s.pending_exit = None;
                } else {
                    s.cancel();
                }
                cx.notify();
            },
        ));
        let bottom = if picking {
            54.
        } else if self.reader.is_none() && !self.editing && self.library.selected.len() > 1 {
            library::SELECTION_HEIGHT + 14.
        } else {
            14.
        };
        Some(
            row()
                .absolute()
                .bottom(px(bottom))
                .w_full()
                .justify_center()
                .child(
                    row()
                        .occlude()
                        .max_w(px(600.))
                        .gap(px(7.))
                        .pl(px(12.))
                        .pr(px(3.))
                        .py(px(3.))
                        .rounded(px(7.))
                        .border_1()
                        .border_color(rgb(p.line))
                        .bg(rgb(p.panel))
                        .shadow_md()
                        .when(failed, |s| s.child(icon("CircleAlert", 16., p.warning)))
                        .child(
                            div()
                                .min_w_0()
                                .id("notice-text")
                                .when(failed, |s| s.role(Role::Alert))
                                .child(text),
                        )
                        .when(can_refresh, |bar| {
                            bar.child(
                                focusable(button("retry-refresh", "Refresh", false, p), p)
                                    .on_click(cx.listener(|s, _, _, cx| s.refresh(cx))),
                            )
                        })
                        .child(close),
                ),
        )
    }
}
