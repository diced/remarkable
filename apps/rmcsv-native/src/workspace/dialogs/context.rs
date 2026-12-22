use super::*;

#[derive(Clone, Copy, PartialEq)]
enum Action {
    Open,
    NewWindow,
    Preview,
    Reveal,
    Export,
    Download,
    CancelDownload,
    Favorite(bool),
    Edit(Operation),
}

impl Action {
    fn shortcut(self, focus_on_menu: bool) -> Option<&'static str> {
        let windows = cfg!(windows);
        Some(match self {
            // As soon as a row takes focus, Return and Space activate that row.
            Self::Open | Self::Preview if focus_on_menu => return None,
            Self::Open => {
                if windows {
                    "Enter"
                } else {
                    "↩"
                }
            }
            Self::NewWindow => {
                if windows {
                    "Ctrl+Enter"
                } else {
                    "⌘↩"
                }
            }
            Self::Preview => "Space",
            Self::Export => {
                if windows {
                    "Ctrl+E"
                } else {
                    "⌘E"
                }
            }
            Self::Edit(Operation::Rename) => "F2",
            Self::Edit(Operation::Trash) => {
                if windows {
                    "Del"
                } else {
                    "⌘⌫"
                }
            }
            _ => return None,
        })
    }

    fn starts_group(self) -> bool {
        matches!(
            self,
            Self::Export | Self::Favorite(_) | Self::Edit(Operation::Trash | Operation::Restore)
        )
    }
}

impl Workspace {
    fn context_actions(&self, inherited: bool, cx: &Cx) -> Vec<(&'static str, Action)> {
        if self.library.selected.is_empty() {
            return vec![];
        }
        let single = self.library.selected.len() == 1;
        let mut actions = vec![];
        if single {
            let Some(first) = self.library.single_selected() else {
                return vec![];
            };
            actions.push(("Open", Action::Open));
            if first.kind != "folder" {
                actions.extend([
                    ("Open in New Window", Action::NewWindow),
                    ("Quick Look", Action::Preview),
                    ("Export…", Action::Export),
                ]);
                let state = self.session.read(cx);
                if state.offline.downloading() == Some(&first.id) {
                    actions.push(("Cancel Download", Action::CancelDownload));
                } else if state.remember
                    && state.offline.downloading().is_none()
                    && !state.offline.contains(&first.id)
                    && !first.trash
                    && !first.inherited_trash
                    && first.content_revision > 0
                    && state.library().is_some_and(|l| !l.offline)
                {
                    actions.push(("Download for Offline Use", Action::Download));
                }
            }
            if self.library.can_reveal() {
                actions.push(("Show in Folder", Action::Reveal));
            }
        }
        if self.session.read(cx).writable() {
            if self.library.in_trash() {
                if !inherited {
                    actions.push(("Restore…", Action::Edit(Operation::Restore)))
                }
            } else {
                let favorite = self.library.any_selected(|d| !d.pinned);
                actions.push((
                    if favorite {
                        "Add to Favorites"
                    } else {
                        "Remove from Favorites"
                    },
                    Action::Favorite(favorite),
                ));
                if single {
                    actions.push(("Rename…", Action::Edit(Operation::Rename)))
                }
                actions.extend([
                    ("Move…", Action::Edit(Operation::Move)),
                    ("Move to Trash…", Action::Edit(Operation::Trash)),
                ]);
            }
        }
        actions
    }

    fn run_context_action(&mut self, action: Action, w: &mut Window, cx: &mut Cx) {
        // Sync can change which actions are still valid while the menu is up.
        if !matches!(self.overlay, Some(Overlay::Context(_)))
            || !self
                .context_actions(self.library.has_inherited_trash(), cx)
                .iter()
                .any(|&(_, a)| a == action)
        {
            return;
        }
        self.dismiss(w, cx);
        match action {
            Action::Edit(op) => self.operation(op, w, cx),
            Action::Open => self.activate(false, false, w, cx),
            Action::NewWindow => self.activate(false, true, w, cx),
            Action::Preview => self.activate(true, false, w, cx),
            Action::Reveal => self.reveal_selected(cx),
            Action::Export => self.export(w, cx),
            Action::Download => {
                if let Some(doc) = self.library.selected_rows().next() {
                    let id = doc.id.clone();
                    self.session.update(cx, |st, cx| st.download(id, cx));
                }
            }
            Action::CancelDownload => self.session.update(cx, |st, cx| {
                st.cancel_download(cx);
            }),
            Action::Favorite(favorite) => self.send(
                self.library
                    .selected_rows()
                    .filter(|d| d.pinned != favorite)
                    .map(|d| {
                        (
                            Change::Favorite {
                                document: d.id.clone(),
                                favorite,
                            },
                            None,
                        )
                    })
                    .collect(),
                cx,
            ),
        }
    }

    pub(in crate::workspace) fn bind_context(&self, root: Stateful<Div>, cx: &Cx) -> Stateful<Div> {
        root.on_action(
            cx.listener(|s, _: &crate::Export, w, cx| s.run_context_action(Action::Export, w, cx)),
        )
        .on_action(cx.listener(|s, _: &crate::Trash, w, cx| {
            s.run_context_action(Action::Edit(Operation::Trash), w, cx)
        }))
        .capture_key_down(cx.listener(|s, e: &KeyDownEvent, w, cx| {
            let m = e.keystroke.modifiers;
            let action = match e.keystroke.key.as_str() {
                "enter" if m.secondary() && m.number_of_modifiers() == 1 => Action::NewWindow,
                "f2" if !m.shift && !m.alt && !m.control && !m.platform => {
                    Action::Edit(Operation::Rename)
                }
                "enter" if !m.modified() && s.focus.is_focused(w) => Action::Open,
                "space" if !m.modified() && s.focus.is_focused(w) => Action::Preview,
                _ => return,
            };
            cx.stop_propagation();
            if !e.is_held {
                s.run_context_action(action, w, cx);
            }
        }))
    }

    pub(super) fn menu(&self, w: &Window, cx: &mut Cx) -> Div {
        let p = self.palette;
        let inherited = self.library.has_inherited_trash();
        let actions = self.context_actions(inherited, cx);
        if !inherited && actions.is_empty() {
            return column().p(px(6.)).child(label("No actions available", p));
        }
        let mut menu = column();
        for (index, (title, action)) in actions.into_iter().enumerate() {
            if index != 0 && action.starts_group() {
                menu = menu.child(div().mx(px(5.)).my(px(4.)).h(px(1.)).bg(rgb(p.line)));
            }
            menu = menu.child(
                row()
                    .id(title)
                    .role(Role::MenuItem)
                    .aria_label(title)
                    .tab_index(0)
                    .focus_visible(move |s| s.bg(rgb(p.selection)))
                    .cursor_pointer()
                    .h(px(26.))
                    .px(px(7.))
                    .rounded(px(4.))
                    .hover(move |s| s.bg(rgb(p.selection)))
                    .when(matches!(action, Action::Edit(Operation::Trash)), |s| {
                        s.text_color(rgb(p.warning))
                    })
                    .child(title)
                    .when_some(action.shortcut(!self.focus.is_focused(w)), |s, key| {
                        s.child(filler()).child(label(key, p))
                    })
                    .on_click(cx.listener(move |s, _, w, cx| {
                        s.run_context_action(action, w, cx);
                    })),
            );
        }
        menu.when(inherited, |m| {
            m.child(label("Restore the enclosing folder first", p).p(px(6.)))
        })
    }
}
