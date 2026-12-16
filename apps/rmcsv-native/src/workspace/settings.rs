use super::*;

mod storage;

fn divider(p: Palette) -> Div {
    div().h(px(1.)).flex_shrink_0().bg(rgb(p.line))
}

impl Workspace {
    // Tray and keyboard commands can replace transient menus, never a file operation.
    pub(super) fn open_panel(
        &mut self,
        panel: fn(PanelFocus) -> Overlay,
        w: &mut Window,
        cx: &mut Cx,
    ) {
        let restore = match &self.overlay {
            Some(Overlay::Operation(_)) => return,
            Some(Overlay::QuickOpen(picker)) => {
                self.value.update(cx, |f, cx| f.set("", cx));
                picker.restore.clone()
            }
            Some(Overlay::Context(_) | Overlay::Filter(_)) => None,
            Some(Overlay::Clipboard(panel) | Overlay::Settings(panel)) => panel.restore.clone(),
            None => w.focused(cx),
        };
        let resume_find = matches!(&self.overlay, Some(Overlay::QuickOpen(_)));
        self.overlay = Some(panel(PanelFocus {
            restore,
            ..Default::default()
        }));
        if resume_find {
            self.search_page_ink(cx);
        }
        w.focus(&self.focus, cx);
        cx.notify();
    }

    pub(super) fn menu_bar_setting(&self, cx: &Cx) -> Div {
        use crate::clipboard::Action;
        let clipboard = &self.session.read(cx).clipboard;
        let p = self.palette;
        #[cfg(windows)]
        let (title, enabled) = (
            "Keep rmcsv in the system tray",
            clipboard.menu_bar || clipboard.tray_unavailable,
        );
        #[cfg(target_os = "macos")]
        let (title, enabled) = ("Keep rmcsv in the menu bar", clipboard.menu_bar);
        let setting = column().gap(px(6.)).child(
            focusable(checkbox(title, enabled, p), p)
                .on_click(move |_, _, _| Action::MenuBar(!enabled).perform()),
        );
        #[cfg(windows)]
        if clipboard.tray_unavailable
            && let Some(reason) = &clipboard.reason
        {
            return setting.child(
                row()
                    .gap(px(8.))
                    .child(
                        div()
                            .min_w_0()
                            .flex_1()
                            .text_size(px(12.))
                            .text_color(rgb(p.warning))
                            .child(reason.clone()),
                    )
                    .child(
                        focusable(button("retry-tray", "Retry", false, p), p)
                            .on_click(|_, _, _| Action::Retry.perform()),
                    ),
            );
        }
        setting
    }

    fn handwriting_setting(&self, cx: &Cx) -> Div {
        use crate::session::Schedule;
        let state = self.session.read(cx);
        let p = self.palette;
        let running = state.indexing.running();
        let schedule = state.prefs.index_schedule;
        let mut options = segmented(p);
        for (name, choice) in [
            ("Manual", Schedule::Manual),
            ("Hourly", Schedule::Hourly),
            ("Every 6 hours", Schedule::SixHours),
            ("Daily", Schedule::Daily),
        ] {
            options = options.child(segment(name, name, choice == schedule, p).on_click(
                cx.listener(move |s, _, _, cx| {
                    s.session
                        .update(cx, |st, cx| st.set_index_schedule(choice, cx))
                }),
            ));
        }
        let hint = if schedule == Schedule::Manual {
            "New pages are indexed as you search."
        } else {
            "Checks for changed pages while the library is open."
        };
        let action = if running { "Stop" } else { "Index now" };
        let mut status = column()
            .flex_1()
            .child(
                div()
                    .font_weight(FontWeight::SEMIBOLD)
                    .child("Handwriting search"),
            )
            .child(label(state.indexing.label(hint), p));
        if let Some((current, total)) = state.indexing.progress() {
            status = status.child(storage::index_progress(current, total, p));
        }
        let start_stop = button("index-now", action, false, p).w(px(92.));
        let clearing = state.storage.clearing.is_some() || state.storage.removing_shared;
        column()
            .gap(px(9.))
            .child(
                row().gap(px(14.)).child(status).child(
                    start_stop
                        .when(clearing, |b| b.opacity(0.45).cursor_default())
                        .when(!clearing, |b| {
                            focusable(b, p).on_click(cx.listener(|s, _, _, cx| {
                                s.session.update(cx, |st, cx| {
                                    if st.indexing.running() {
                                        st.stop_index(cx);
                                    } else {
                                        st.start_index(cx);
                                    }
                                })
                            }))
                        }),
                ),
            )
            .child(row().child("Index schedule").child(filler()).child(options))
            .child(
                focusable(
                    checkbox(
                        "Only run scheduled indexing when plugged in",
                        !state.prefs.index_on_battery,
                        p,
                    ),
                    p,
                )
                .on_click(cx.listener(move |s, _, _, cx| {
                    s.session
                        .update(cx, |st, cx| st.toggle_index_on_battery(cx))
                })),
            )
            .child(
                column()
                    .gap(px(2.))
                    .child(
                        focusable(
                            checkbox(
                                "Sync handwriting between computers",
                                state.syncs_handwriting(),
                                p,
                            ),
                            p,
                        )
                        .when(clearing, |b| b.opacity(0.45).cursor_default())
                        .when(!clearing, |b| {
                            b.on_click(cx.listener(|s, _, _, cx| {
                                s.session
                                    .update(cx, |st, cx| st.toggle_handwriting_sync(cx))
                            }))
                        }),
                    )
                    .child(
                        label("Shares encrypted results. Searches stay on this device.", p)
                            .ml(px(23.)),
                    ),
            )
    }

    pub(crate) fn settings(&mut self, w: &mut Window, cx: &mut Cx) {
        if !matches!(self.overlay, Some(Overlay::Settings(_))) {
            self.open_panel(Overlay::Settings, w, cx);
        }
    }

    fn settings_header(&self, panel: &PanelFocus, cx: &Cx) -> Div {
        let p = self.palette;
        let state = self.session.read(cx);
        let mut header = row().child(
            div()
                .flex_1()
                .text_size(px(15.))
                .font_weight(FontWeight::SEMIBOLD)
                .child("Settings"),
        );
        let mut tools = row().flex_1().justify_end().gap(px(3.));
        if state.client.is_some() {
            let mut tabs = segmented(p);
            for (name, storage) in [("General", false), ("Storage", true)] {
                tabs = tabs.child(
                    segment(name, name, panel.storage == storage, p)
                        .w(px(82.))
                        .on_click(cx.listener(move |s, _, _, cx| {
                            if let Some(Overlay::Settings(panel)) = &mut s.overlay
                                && panel.storage != storage
                            {
                                panel.storage = storage;
                                if storage {
                                    s.session.update(cx, |st, cx| st.measure_storage(cx));
                                }
                                cx.notify();
                            }
                        })),
                );
            }
            header = header.child(tabs);
            if panel.storage {
                let refresh = glyph("refresh-storage", "Sync", "Refresh storage usage", p);
                let busy = state.storage.busy();
                tools = tools.child(
                    refresh
                        .when(busy, |b| b.opacity(0.45).cursor_default())
                        .when(!busy, |b| {
                            focusable(b, p).on_click(cx.listener(|s, _, _, cx| {
                                s.session.update(cx, |st, cx| st.measure_storage(cx))
                            }))
                        }),
                );
            }
        }
        header.child(
            tools.child(
                focusable(glyph("done", "X", "Close", p), p)
                    .on_click(cx.listener(|s, _, w, cx| s.dismiss(w, cx))),
            ),
        )
    }

    pub(super) fn preferences(&self, panel: &PanelFocus, cx: &mut Cx) -> Div {
        let p = self.palette;
        let state = self.session.read(cx);
        let mut view = column()
            .w(px(464.))
            .flex_shrink_0()
            .gap(px(14.))
            .child(self.settings_header(panel, cx));
        if panel.storage && state.client.is_some() {
            return view.child(self.storage_view(cx));
        }
        let mut choices = segmented(p);
        for (name, theme) in [
            ("System", Appearance::System),
            ("Light", Appearance::Light),
            ("Dark", Appearance::Dark),
        ] {
            choices = choices.child(
                segment(name, name, theme == state.prefs.appearance, p)
                    .w(px(70.))
                    .on_click(cx.listener(move |s, _, _, cx| s.set_appearance(theme, cx))),
            );
        }
        view = view.child(
            column()
                .gap(px(7.))
                .child(row().child("Appearance").child(filler()).child(choices))
                .child(self.menu_bar_setting(cx)),
        );
        if state.library().is_some() {
            view = view.child(divider(p)).child(self.handwriting_setting(cx));
        }
        if let Some(client) = &state.client {
            let account = column()
                .flex_1()
                .child(
                    div()
                        .font_weight(FontWeight::SEMIBOLD)
                        .truncate()
                        .child(client.username().to_owned()),
                )
                .child(label(client.server().to_owned(), p).truncate());
            let sign_out = button("logout", "Sign out", false, p).w(px(92.));
            let available = state.can_sign_out();
            view = view.child(divider(p)).child(
                column()
                    .gap(px(5.))
                    .child(
                        row().gap(px(10.)).child(account).child(
                            sign_out
                                .when(!available, |b| b.opacity(0.45).cursor_default())
                                .when(available, |b| {
                                    focusable(b, p).on_click(cx.listener(|s, _, w, cx| {
                                        s.request_exit(Exit::SignOut, w, cx)
                                    }))
                                }),
                        ),
                    )
                    .child(label(
                        if state.remember {
                            "Signing out clears local bookmarks, offline files and the index."
                        } else {
                            "Quitting signs you out and clears local bookmarks."
                        },
                        p,
                    )),
            );
            if let Some(lib) = state.library()
                && !lib.issues.is_empty()
            {
                let mut issues = column()
                    .id("issues")
                    .track_scroll(&panel.scroll)
                    .max_h(px(180.))
                    .overflow_y_scroll()
                    .gap(px(4.));
                for (issue, group) in lib.issues.iter().zip(&panel.rows) {
                    let id = issue.id.clone();
                    let mut item = row()
                        .track_focus(group)
                        .p(px(3.))
                        .gap(px(5.))
                        .flex_shrink_0()
                        .child(
                            column()
                                .flex_1()
                                .child(div().truncate().child(issue.name.clone()))
                                .child(label(issue.message.clone(), p)),
                        );
                    let available =
                        state.status.is_none() && !state.saving() && self.progress.is_none();
                    let upload = issue.original.is_some();
                    if let Some(name) = issue.original.clone() {
                        let key = id.clone();
                        item = item.child(
                            button(
                                SharedString::from(format!("recover-{id}")),
                                "Save…",
                                false,
                                p,
                            )
                            .when(!available, |b| b.opacity(0.45))
                            .when(available, |b| {
                                focusable(b, p).on_click(cx.listener(move |s, _, _, cx| {
                                    s.recover_upload(key.clone(), name.clone(), cx);
                                }))
                            }),
                        );
                    }
                    if issue.dismissible && !lib.offline {
                        let enabled = available && lib.writable;
                        item = item.child(
                            button(
                                SharedString::from(format!("dismiss-{id}")),
                                if upload { "Discard…" } else { "Dismiss…" },
                                false,
                                p,
                            )
                            .when(!enabled, |b| b.opacity(0.45))
                            .when(enabled, |b| {
                                focusable(b, p).on_click(cx.listener(move |s, _, w, cx| {
                                    s.discard_change(id.clone(), upload, w, cx);
                                }))
                            }),
                        );
                    }
                    issues = issues.child(item);
                }
                view = view
                    .child(row().child("Sync issues").child(filler()).when_some(
                        self.progress.as_ref().or(state.status.as_ref()),
                        |r, status| r.child(label(status.clone(), p).truncate()),
                    ))
                    .child(issues);
            }
        }
        view
    }

    fn recover_upload(&mut self, id: String, name: String, cx: &mut Cx) {
        let state = self.session.read(cx);
        if self.progress.is_some() || state.status.is_some() || state.saving() {
            return;
        }
        let Some(client) = state.client.clone() else {
            return;
        };
        // Only this window can present the save panel. Closing it cancels
        // the read, while other windows can still refresh their libraries.
        self.task(
            "Recovering…",
            async move { client.recover(&id).await },
            move |s, bytes, cx| s.save_file(name, bytes, cx),
            cx,
        );
    }

    fn discard_change(&self, id: String, upload: bool, w: &mut Window, cx: &mut Cx) {
        let (title, detail, action) = if upload {
            (
                "Discard the queued upload?",
                "This removes the queued original. Use Save first if you need a local copy.",
                "Discard Upload",
            )
        } else {
            (
                "Dismiss this sync issue?",
                "This permanently removes the failed change and any attached file from the queue.",
                "Dismiss",
            )
        };
        self.confirm_removal(title, detail, action, w, cx, move |st, cx| {
            st.dismiss(id, cx)
        });
    }

    fn confirm_removal(
        &self,
        title: &str,
        detail: &str,
        action: &'static str,
        w: &mut Window,
        cx: &mut Cx,
        confirm: impl FnOnce(&mut Session, &mut Context<Session>) + 'static,
    ) {
        let generation = self.generation;
        let response = w.prompt(
            PromptLevel::Warning,
            title,
            Some(detail),
            &[PromptButton::cancel("Cancel"), PromptButton::new(action)],
            cx,
        );
        cx.spawn(async move |this, cx| {
            if matches!(response.await, Ok(1)) {
                let _ = this.update(cx, |s, cx| {
                    if s.session.read(cx).generation == generation {
                        s.session.update(cx, confirm);
                    }
                });
            }
        })
        .detach();
    }
}
