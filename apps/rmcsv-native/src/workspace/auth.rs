use super::*;

fn can_remember_sign_in() -> bool {
    #[cfg(target_os = "macos")]
    {
        unsafe extern "C" {
            fn rmcsv_credential_available() -> i32;
        }
        // SAFETY: Swift reads the platform capability without requesting access.
        static AVAILABLE: std::sync::LazyLock<bool> =
            std::sync::LazyLock::new(|| unsafe { rmcsv_credential_available() != 0 });
        *AVAILABLE
    }
    #[cfg(not(target_os = "macos"))]
    {
        cfg!(windows)
    }
}

impl Workspace {
    pub(super) fn sign_in(&mut self, window: &mut Window, cx: &mut Cx) {
        for (field, message) in [
            (&self.address, "Enter your notebook server address."),
            (&self.username, "Enter your username."),
            (&self.password, "Enter your password."),
        ] {
            let input = field.read(cx).value();
            if input.is_empty() || (field != &self.password && input.trim().is_empty()) {
                window.focus(&field.focus_handle(cx), cx);
                self.error = Some(message.into());
                cx.notify();
                return;
            }
        }
        let address = self.address.read(cx).value().trim();
        let address = if address.contains("://") {
            address.to_owned()
        } else {
            format!("https://{address}")
        };
        let username = self.username.read(cx).value().trim().to_owned();
        let password = self.password.update(cx, |v, cx| v.take_secret(cx));
        self.error = None;
        self.session.update(cx, |s, cx| {
            s.login(address, username, password, self.remember_sign_in, cx)
        });
    }

    pub(super) fn retry_sign_in(&mut self, window: &mut Window, cx: &mut Cx) {
        let state = self.session.read(cx);
        if state.client.is_some() {
            self.refresh(cx);
        } else if state.failed_resume {
            self.session.update(cx, |s, cx| s.resume(cx));
        } else {
            self.sign_in(window, cx);
        }
    }

    pub(super) fn auth(&self, window: &Window, cx: &mut Cx) -> Div {
        let p = self.palette;
        let state = self.session.read(cx);
        let error = self.error.as_deref().or_else(|| state.notice());
        let heading = row()
            .gap(px(9.))
            .mb(px(5.))
            .child(icon("NotebookMark", 27., p.accent))
            .child(
                div()
                    .text_size(px(22.))
                    .font_weight(FontWeight::SEMIBOLD)
                    .child("rmcsv"),
            );
        let mut form = column().w(px(310.)).gap(px(10.)).tab_group().child(heading);
        if let Some(status) = &state.status {
            form = form.child(label(status.clone(), p));
        } else {
            let resumed = state.client.is_some() || state.failed_resume;
            if !resumed {
                form = form
                    .child(label("Notebook server", p))
                    .child(self.address.clone())
                    .child(self.username.clone())
                    .child(self.password.clone());
                if can_remember_sign_in() {
                    form = form.child(
                        focusable(
                            checkbox(
                                if cfg!(windows) {
                                    "Keep me signed in on this PC"
                                } else {
                                    "Keep me signed in on this Mac"
                                },
                                self.remember_sign_in,
                                p,
                            ),
                            p,
                        )
                        .on_click(cx.listener(|s, _, _, cx| {
                            s.remember_sign_in = !s.remember_sign_in;
                            cx.notify();
                        })),
                    );
                } else {
                    form = form.child(label("This session ends when you quit.", p));
                }
            }
            if let Some(message) = error {
                form = form.child(
                    row()
                        .gap(px(7.))
                        .items_start()
                        .id("sign-in-error")
                        .role(Role::Alert)
                        .child(icon("CircleAlert", 15., p.warning))
                        .child(
                            div()
                                .flex_1()
                                .min_w_0()
                                .text_size(px(12.))
                                .text_color(rgb(p.warning))
                                .child(message.to_owned()),
                        ),
                );
            }
            let title = if resumed { "Try again" } else { "Sign in" };
            form = form.child(
                focusable(button("sign-in", title, true, p), p)
                    .on_click(cx.listener(|s, _, w, cx| s.retry_sign_in(w, cx))),
            );
            if resumed && state.can_sign_out() {
                let title = if state.failed_resume || state.remember {
                    "Forget saved sign-in"
                } else {
                    "Sign out"
                };
                form = form.child(
                    focusable(button("forget", title, false, p), p)
                        .on_click(cx.listener(|s, _, w, cx| s.request_exit(Exit::SignOut, w, cx))),
                );
            }
        }
        column()
            .size_full()
            .child(
                self.bar(
                    window,
                    "rmcsv".into(),
                    div(),
                    row()
                        .gap(px(3.))
                        .child(
                            glyph("clipboard", "Clipboard", "Universal Clipboard", p)
                                .on_click(cx.listener(|s, _, w, cx| s.show_clipboard(w, cx))),
                        )
                        .child(
                            glyph("settings", "Settings", "Settings", p)
                                .on_click(cx.listener(|s, _, w, cx| s.settings(w, cx))),
                        ),
                ),
            )
            .child(
                column()
                    .flex_1()
                    .items_center()
                    .justify_center()
                    .pb(px(35.))
                    .child(form),
            )
    }
}
