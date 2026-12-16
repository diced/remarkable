use super::*;
use crate::clipboard::{Action as Clip, State};

fn control(label: &'static str, command: Clip, primary: bool, p: Palette) -> Stateful<Div> {
    focusable(button(label, label, primary, p), p).on_click(move |_, _, _| command.perform())
}

fn check(label: &'static str, checked: bool, command: Clip, p: Palette) -> Stateful<Div> {
    focusable(checkbox(label, checked, p), p).on_click(move |_, _, _| command.perform())
}

#[cfg(target_os = "macos")]
fn notifications(status: crate::clipboard::NotificationStatus, p: Palette) -> Div {
    use crate::clipboard::NotificationStatus::*;

    let title = "Notify when copied from reMarkable";
    let settings = || control("System Settings…", Clip::NotificationSettings, false, p);
    match status {
        Unrequested => row().child(title).child(filler()).child(control(
            "Allow…",
            Clip::Notifications(true),
            false,
            p,
        )),
        Blocked => row()
            .child(label("Notifications are off in macOS", p))
            .child(filler())
            .child(settings()),
        Quiet => row()
            .child(check("Notifications", true, Clip::Notifications(false), p))
            .child(filler())
            .child(label("Banners off", p))
            .gap(px(6.))
            .child(settings()),
        Failed => row()
            .child(check("Notifications", true, Clip::Notifications(false), p))
            .child(filler())
            .child(label("Couldn’t notify", p).text_color(rgb(p.warning)))
            .gap(px(6.))
            .child(control("Retry", Clip::TestNotification, false, p)),
        Off | On => row()
            .child(check(
                title,
                status == On,
                Clip::Notifications(status == Off),
                p,
            ))
            .child(filler())
            .when(status == On, |r| {
                r.child(control("Test", Clip::TestNotification, false, p))
            }),
    }
}

fn devices(state: &State, panel: &PanelFocus, p: Palette) -> Stateful<Div> {
    let mut list = column()
        .id("paired-list")
        .role(Role::ListBox)
        .aria_label("Paired tablets");
    let mut others = column()
        .id("clip-devices")
        .track_scroll(&panel.scroll)
        .overflow_y_scroll();
    let mut groups = panel.rows.iter();
    let mut rows = 3;
    for (i, name) in state.devices.iter().enumerate() {
        let selected = state.selected == Some(i);
        let name = SharedString::from(name.clone());
        let item = row()
            .id(("clip-device", i))
            .h(px(36.))
            .flex_shrink_0()
            .pl(px(5.))
            .when(!selected, |item| item.py(px(3.)).pr(px(3.)))
            .gap(px(6.))
            .rounded(px(5.))
            .child(
                row()
                    .id(("choose-device", i))
                    .flex_1()
                    .min_w_0()
                    .h_full()
                    .gap(px(6.))
                    .role(Role::ListBoxOption)
                    .rounded(px(4.))
                    .aria_label(name.clone())
                    .aria_selected(selected)
                    .when(!selected, |r| {
                        focusable(r, p)
                            .cursor_pointer()
                            .hover(move |s| s.bg(rgb(p.hover)))
                            .on_click(move |_, _, _| Clip::Select(i as i32).perform())
                    })
                    .child(
                        div()
                            .w(px(15.))
                            .flex_shrink_0()
                            .when(selected, |r| r.child(icon("Check", 14., p.accent))),
                    )
                    .child(div().flex_1().truncate().child(name.clone()))
                    .when(name.len() > 20, |r| {
                        r.tooltip(move |_, cx| cx.new(|_| Tip(name.to_string(), p)).into())
                    }),
            )
            .when(selected, |r| {
                r.child(control("Address…", Clip::Address, false, p))
                    .child(control("Unpair…", Clip::Unpair, false, p))
            });
        if selected {
            list = list.child(item);
            rows -= 1;
        } else {
            others =
                others.child(item.when_some(groups.next(), |row, group| row.track_focus(group)));
        }
    }
    // Keep the active tablet and its actions visible when browsing other peers.
    list.child(others.max_h(px(36. * rows as f32)))
}

fn lifetime(ttl: u32, p: Palette) -> Div {
    row()
        .gap(px(2.))
        .child(label("Expire after", p))
        .child(filler())
        .children(
            [
                (15, "15s"),
                (30, "30s"),
                (60, "1m"),
                (120, "2m"),
                (300, "5m"),
                (900, "15m"),
                (3600, "1h"),
            ]
            .into_iter()
            .map(|(seconds, caption)| {
                let picked = ttl == seconds as u32;
                row()
                    .id(caption)
                    .role(Role::Button)
                    .aria_label(format!("Expire after {seconds} seconds"))
                    .aria_toggled(picked.into())
                    .cursor_pointer()
                    .rounded(px(4.))
                    .h(px(25.))
                    .px(px(7.))
                    .text_size(px(12.))
                    .when(picked, |r| r.bg(rgb(p.selection)).text_color(rgb(p.accent)))
                    .when(!picked, |r| {
                        focusable(r, p)
                            .hover(move |s| s.bg(rgb(p.hover)))
                            .on_click(move |_, _, _| Clip::Lifetime(seconds).perform())
                    })
                    .child(caption)
            }),
        )
}

impl Workspace {
    pub(crate) fn show_clipboard(&mut self, w: &mut Window, cx: &mut Cx) {
        if !matches!(self.overlay, Some(Overlay::Clipboard(_))) {
            self.open_panel(Overlay::Clipboard, w, cx);
            #[cfg(windows)]
            self.prepare_clipboard_prompt(w, cx);
        }
    }

    #[cfg(windows)]
    pub(super) fn prepare_clipboard_prompt(&mut self, w: &mut Window, cx: &mut Cx) {
        let Some(Overlay::Clipboard(panel)) = &mut self.overlay else {
            return;
        };
        let prompt = self
            .session
            .read(cx)
            .clipboard
            .state
            .as_ref()
            .and_then(|s| s.prompt.clone());
        let id = prompt.as_ref().map(|p| p.id);
        if panel.prompt_id == id {
            return;
        }
        panel.prompt_id = id;
        if let Some(initial) = prompt.and_then(|p| p.initial.clone()) {
            self.value.update(cx, |field, cx| {
                field.placeholder("Tablet IP address or hostname", cx);
                field.select_text(initial, cx);
            });
            w.focus(&self.value.focus_handle(cx), cx);
        } else {
            self.value.update(cx, |field, cx| field.set("", cx));
            w.focus(&self.focus, cx);
        }
    }

    #[cfg(windows)]
    pub(super) fn answer_clipboard(&self, id: u64, w: &mut Window, cx: &mut Cx) {
        crate::clipboard::answer(id, self.value.read(cx).value().to_owned());
        w.focus(&self.focus, cx);
    }

    pub(super) fn clipboard_sheet(&self, panel: &PanelFocus, cx: &mut Cx) -> Div {
        let p = self.palette;
        let session = self.session.read(cx);
        let clipboard = &session.clipboard;
        let sheet = column().w(px(388.)).gap(px(11.)).child(
            row()
                .gap(px(7.))
                .font_weight(FontWeight::SEMIBOLD)
                .child(icon("Clipboard", 17., p.accent))
                .child("Universal Clipboard")
                .child(filler())
                .child(
                    focusable(glyph("done", "X", "Close", p), p)
                        .on_click(cx.listener(|s, _, w, cx| s.dismiss(w, cx))),
                ),
        );
        let sheet = sheet.when(session.pairing_warning, |sheet| {
            let checking = session.pairing_check.is_some();
            sheet.child(
                row()
                    .gap(px(10.))
                    .child(
                        div().flex_1().min_w_0().text_size(px(12.)).text_color(rgb(p.warning))
                            .child("Couldn’t protect your pairing. Unlock this device and check folder permissions."),
                    )
                    .when(checking, |r| r.child(label("Checking…", p)))
                    .when(!checking, |r| {
                        r.child(focusable(button("check-pairing", "Retry", false, p), p)
                            .on_click(cx.listener(|s, _, _, cx| crate::clipboard::check_pairing(&s.session, cx))))
                    }),
            )
        });
        let menu_bar = self.menu_bar_setting(cx);
        if !clipboard.enabled {
            return sheet
                .child("Share text, links and images with your reMarkable over Wi-Fi or Tailscale.")
                .child(label(
                    "Works while signed out. Automatic sync is optional.",
                    p,
                ))
                .child(menu_bar)
                .child(row().child(filler()).child(control(
                    "Enable Clipboard",
                    Clip::Enable,
                    true,
                    p,
                )));
        }
        let disable = control("Turn off", Clip::Disable, false, p);
        let Some(state) = &clipboard.state else {
            #[cfg(windows)]
            if clipboard.tray_unavailable {
                return sheet.child(menu_bar).child(row().child(disable));
            }
            return sheet
                .child(
                    clipboard
                        .reason
                        .as_deref()
                        .unwrap_or("Starting Clipboard…")
                        .to_owned(),
                )
                .child(menu_bar)
                .child(row().child(disable).child(filler()).child(control(
                    "Retry",
                    Clip::Retry,
                    true,
                    p,
                )));
        };
        #[cfg(windows)]
        if let Some(prompt) = &state.prompt {
            let id = prompt.id;
            return sheet
                .child(prompt.message.clone())
                .when(prompt.initial.is_some(), |s| s.child(self.value.clone()))
                .child(
                    row()
                        .gap(px(7.))
                        .child(filler())
                        .child(control("Cancel", Clip::Cancel, false, p))
                        .child(
                            focusable(button("clipboard-confirm", prompt.button, true, p), p)
                                .on_click(
                                    cx.listener(move |s, _, w, cx| s.answer_clipboard(id, w, cx)),
                                ),
                        ),
                );
        }
        if state.busy {
            return sheet.child(
                row()
                    .child(state.status.clone())
                    .child(filler())
                    .child(control("Cancel", Clip::Cancel, false, p)),
            );
        }
        #[cfg(target_os = "macos")]
        let menu_bar = match clipboard.notifications {
            Some(status) => column()
                .gap(px(11.))
                .child(notifications(status, p))
                .child(menu_bar),
            None => menu_bar,
        };
        if state.devices.is_empty() {
            return sheet
                .when(!state.feedback.is_empty(), |s| {
                    s.child(label(state.feedback.clone(), p).text_color(rgb(p.accent)))
                })
                .child("On your reMarkable, open PC sync → Pair PC.")
                .child(label(
                    "Enter the tablet’s address, then compare the eight digits on both devices.",
                    p,
                ))
                .child(menu_bar)
                .child(row().child(disable).child(filler()).child(control(
                    "Pair reMarkable…",
                    Clip::Pair,
                    true,
                    p,
                )));
        }
        let message = if state.feedback.is_empty() {
            div().child(state.status.clone())
        } else {
            label(state.feedback.clone(), p).text_color(rgb(p.accent))
        };
        let sheet = sheet
            .child(
                row()
                    .min_h(px(36.))
                    .gap(px(6.))
                    .child(message.min_w_0().flex_1())
                    .when(state.can_send, |s| {
                        s.child(control("Send to reMarkable", Clip::Send, true, p))
                    })
                    .when(state.can_reconnect, |s| {
                        s.child(control("Connect now", Clip::Reconnect, false, p))
                    }),
            )
            .child(devices(state, panel, p))
            .child(div().h(px(1.)).bg(rgb(p.line)))
            .child(
                row()
                    .child(check(
                        if state.connected {
                            "Pause sync"
                        } else {
                            "Pause when connected"
                        },
                        state.paused,
                        Clip::Pause,
                        p,
                    ))
                    .child(filler())
                    .when(state.connected, |r| {
                        r.child(check("Automatic sync", state.automatic, Clip::Automatic, p))
                    }),
            )
            .when_some(state.ttl, |s, ttl| s.child(lifetime(ttl, p)));
        sheet
            .child(menu_bar)
            .child(row().child(disable).child(filler()).child(control(
                "Pair another…",
                Clip::Pair,
                false,
                p,
            )))
    }
}
