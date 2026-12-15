use super::*;

impl Workspace {
    pub(super) fn notice(&self, cx: &mut Cx) -> Option<Div> {
        let p = self.palette;
        let signed_in = self.signed_in;
        let picking = self.picking();
        let error = self
            .error
            .clone()
            .or_else(|| self.session.read(cx).notice().map(str::to_owned));
        let failed = error.is_some();
        let can_refresh = signed_in && failed && self.error.is_none() && {
            let state = self.session.read(cx);
            state.status.is_none() && !state.writable()
        };
        let waiting = self.pending_exit.is_some() && !failed;
        let notice = error.or_else(|| {
            if self.pending_exit.is_some() {
                let status = self.session.read(cx).status.as_deref().unwrap_or("Saving…");
                Some(format!("{status}  Will close when finished."))
            } else if picking {
                None
            } else {
                self.progress.clone()
            }
        });
        let text = notice.filter(|_| signed_in || waiting)?;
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
                        .child(div().min_w_0().child(text))
                        .when(can_refresh, |bar| {
                            bar.child(
                                button("retry-refresh", "Refresh", false, p)
                                    .on_click(cx.listener(|s, _, _, cx| s.refresh(cx))),
                            )
                        })
                        .child(
                            glyph(
                                "dismiss",
                                "X",
                                if waiting {
                                    "Keep open"
                                } else if failed {
                                    "Dismiss"
                                } else {
                                    "Cancel"
                                },
                                p,
                            )
                            .on_click(cx.listener(
                                move |s, _, _, cx| {
                                    if waiting {
                                        s.pending_exit = None;
                                    } else if failed {
                                        if s.error.take().is_none() {
                                            s.session.update(cx, |st, cx| {
                                                st.dismiss_notice();
                                                cx.notify()
                                            });
                                        }
                                    } else {
                                        s.cancel()
                                    }
                                    cx.notify()
                                },
                            )),
                        ),
                ),
        )
    }
}
