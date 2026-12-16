use super::*;

impl Workspace {
    pub(super) fn toolbar_button(
        &self,
        button: Stateful<Div>,
        enabled: bool,
        cx: &Cx,
        action: impl Fn(&mut Self, &mut Window, &mut Cx) + 'static,
    ) -> Stateful<Div> {
        if !enabled {
            return button.opacity(0.38).cursor_default();
        }
        focusable(button, self.palette)
            .when(self.reader.is_none(), |b| b.tab_index(1))
            .on_click(cx.listener(move |s, event, w, cx| {
                // A mouse click should leave Space available for paging. Keyboard
                // users can keep activating the same control with Space or Return.
                if matches!(event, ClickEvent::Mouse(_)) {
                    w.focus(&s.focus, cx);
                }
                action(s, w, cx);
            }))
    }

    pub(super) fn step_focus(&self, backwards: bool, w: &mut Window, cx: &mut Cx) {
        // GPUI's tab order spans the entire window. A modal group must wrap
        // within itself, including when a refresh removes the active control.
        let mut first = None;
        loop {
            if backwards {
                w.focus_prev(cx)
            } else {
                w.focus_next(cx)
            }
            if self.overlay.is_none()
                && self.editing
                && let Some(editor) = &self.editor
            {
                editor.reveal_control(w, cx);
            }
            if self.overlay.is_none() {
                return;
            }
            if self.sheet_focus.contains_focused(w, cx) {
                if let Some(Overlay::Clipboard(panel) | Overlay::Settings(panel)) = &self.overlay {
                    panel.reveal(w, cx);
                }
                return;
            }
            let Some(focused) = w.focused(cx) else { break };
            if first == Some(focused.clone()) {
                break;
            }
            first.get_or_insert(focused);
        }
        w.focus(&self.focus, cx);
    }

    fn key(&mut self, e: &KeyDownEvent, w: &mut Window, cx: &mut Cx) {
        let key = &e.keystroke.key;
        // A held key can outlive the dialog or preview that handled its first press.
        if e.is_held && matches!(key.as_str(), "enter" | "escape" | "space") {
            return;
        }
        if key == "escape" && self.pending_exit.take().is_some() {
            cx.stop_propagation();
            cx.notify();
            return;
        }
        if self.quick_open_key(e, w, cx) || self.find_key(e, w, cx) || self.library_key(e, w, cx) {
            return;
        }
        let modifiers = e.keystroke.modifiers;
        if cfg!(windows) && (modifiers.control || modifiers.alt || modifiers.platform) {
            return;
        }
        // Escape dismisses the visible alert before leaving its page or canceling work.
        if key == "escape"
            && self.overlay.is_none()
            && (self.editing || self.picker.as_ref().is_none_or(|p| p.menu.is_none()))
            && (self.error.is_some()
                || (self.signed_in && self.session.read(cx).notice().is_some()))
        {
            self.dismiss_error(cx);
            cx.stop_propagation();
            return;
        }
        if self.overlay.is_none() && !self.editing && self.picker.is_some() {
            self.export_key(e, w, cx);
            return;
        }
        if self.destination_key(e, cx) {
            cx.stop_propagation();
            return;
        }
        let menu = matches!(self.overlay, Some(Overlay::Context(_) | Overlay::Filter(_)));
        if key == "tab" || (menu && matches!(key.as_str(), "up" | "down" | "home" | "end")) {
            let backwards = key == "up" || key == "end" || (key == "tab" && modifiers.shift);
            if matches!(key.as_str(), "home" | "end") {
                w.focus(&self.focus, cx);
            }
            self.step_focus(backwards, w, cx);
            cx.stop_propagation();
            return;
        }
        if key == "escape" {
            if self.overlay.is_some() {
                self.dismiss(w, cx)
            } else if self.search.focus_handle(cx).is_focused(w) {
                self.search.update(cx, |v, cx| v.set("", cx));
                self.change_search(String::new(), cx);
                w.focus(&self.focus, cx);
            } else if self.progress.is_some() {
                self.cancel();
                cx.notify();
            } else if self.signed_in && !self.focus.is_focused(w) {
                w.focus(&self.focus, cx)
            } else if w.is_fullscreen() {
                w.toggle_fullscreen()
            } else if self.reader.is_some() || self.editing {
                self.back(w, cx);
            } else {
                self.library.clear_selection();
                cx.notify();
            }
            return;
        }
        if modifiers.platform {
            return;
        }
        if self.overlay.is_some() {
            if key == "enter"
                && (self.focus.is_focused(w) || self.value.focus_handle(cx).is_focused(w))
            {
                self.confirm(w, cx)
            }
            return;
        }
        if self.session.read(cx).library().is_none() {
            if key == "enter" && self.session.read(cx).status.is_none() {
                if self.focus.is_focused(w) {
                    self.retry_sign_in(w, cx);
                } else if [&self.address, &self.username, &self.password]
                    .iter()
                    .any(|field| field.focus_handle(cx).is_focused(w))
                {
                    self.sign_in(w, cx);
                }
            }
            return;
        }
        if self.editing {
            self.editor_key(e, w, cx);
            return;
        }
        if self.reader.is_some() && !self.focus.is_focused(w) {
            match key.as_str() {
                "enter" | "space" => return,
                "up" | "down" | "left" | "right" | "home" | "end" | "pageup" | "pagedown" => {
                    w.focus(&self.focus, cx);
                }
                _ => {}
            }
        }
        self.reader_key(e, cx);
    }

    pub(super) fn bind_commands(
        &self,
        root: Stateful<Div>,
        w: &Window,
        cx: &mut Cx,
    ) -> Stateful<Div> {
        let browsing = self.browsing();
        let picking = self.picking();
        root.on_key_down(cx.listener(Self::key))
            .on_action(cx.listener(move |s, _: &crate::Close, w, cx| {
                if s.overlay.is_some() || (picking && s.pending_output.is_none()) {
                    s.back(w, cx)
                } else {
                    s.request_exit(Exit::Close, w, cx)
                }
            }))
            .when(self.can_quick_open(), |root| {
                root.on_action(cx.listener(|s, _: &crate::QuickOpen, w, cx| s.quick_open(w, cx)))
            })
            .on_action(cx.listener(|s, _: &crate::Import, w, cx| s.import(w, cx)))
            .on_action(cx.listener(move |s, _: &crate::NewFolder, w, cx| {
                if browsing {
                    s.operation(Operation::New, w, cx)
                }
            }))
            .on_action(cx.listener(move |s, _: &crate::Search, w, cx| {
                if browsing {
                    w.focus(&s.search.focus_handle(cx), cx);
                    s.search.update(cx, |field, cx| field.select_all(w, cx));
                } else if s.editing && s.overlay.is_none() {
                    s.find_source(w, cx);
                } else if s.overlay.is_none() && !picking {
                    s.open_find(w, cx);
                }
            }))
            .when(self.can_go_to_page(), |root| {
                root.on_action(
                    cx.listener(|s, _: &crate::GoToPage, w, cx| {
                        s.operation(Operation::Page, w, cx)
                    }),
                )
            })
            .when(self.overlay.is_none() && !picking, |root| {
                if self.editing {
                    root.on_action(cx.listener(|s, _: &crate::DuplicatePages, _, cx| {
                        s.edit(editor::Edit::Duplicate, cx)
                    }))
                } else if self
                    .reader
                    .as_ref()
                    .is_some_and(|r| !r.quick && !r.doc.pages.is_empty())
                {
                    root.on_action(
                        cx.listener(|s, _: &crate::BookmarkPage, _, cx| s.bookmark_page(cx)),
                    )
                } else {
                    root
                }
            })
            .on_action(cx.listener(|s, _: &crate::Refresh, _, cx| s.refresh(cx)))
            .when_else(
                matches!(self.overlay, Some(Overlay::Context(_))),
                |root| self.bind_context(root, cx),
                |root| root.on_action(cx.listener(|s, _: &crate::Export, w, cx| s.export(w, cx))),
            )
            .on_action(cx.listener(|s, _: &crate::Back, w, cx| {
                if !s.revisit(false, w, cx) {
                    s.back(w, cx);
                }
            }))
            .when(self.can_go_forward(), |root| {
                root.on_action(cx.listener(|s, _: &crate::Forward, w, cx| {
                    s.revisit(true, w, cx);
                }))
            })
            .when(browsing, |root| {
                root.on_action(cx.listener(|s, _: &crate::Forward, w, cx| {
                    w.focus(&s.focus, cx);
                    s.history(true, cx)
                }))
                .on_action(cx.listener(
                    |s, action: &library::GoToPlace, w, cx| {
                        w.focus(&s.focus, cx);
                        s.visit(action.0.to_string(), cx);
                    },
                ))
            })
            .when(
                browsing
                    && self.focus.is_focused(w)
                    && !self.library.selected.is_empty()
                    && !self.library.in_trash()
                    && self.session.read(cx).writable(),
                |root| {
                    root.on_action(cx.listener(|s, _: &crate::Trash, w, cx| {
                        if s.focus.is_focused(w) {
                            s.operation(Operation::Trash, w, cx);
                        }
                    }))
                },
            )
            .on_action(cx.listener(move |s, _: &crate::SelectAll, w, cx| {
                if browsing {
                    s.cancel_library_open();
                    s.library.select_all();
                    cx.notify()
                } else if picking && s.overlay.is_none() {
                    s.select_all_pages(w, cx)
                } else if s.editing && s.overlay.is_none() {
                    s.edit(editor::Edit::SelectAll, cx)
                }
            }))
            .on_action(cx.listener(|s, _: &crate::Settings, w, cx| s.settings(w, cx)))
            .on_action(cx.listener(|s, _: &crate::OpenClipboard, w, cx| s.show_clipboard(w, cx)))
            .when(self.copyable_page().is_some(), |r| {
                r.on_action(cx.listener(|s, _: &crate::CopyPage, _, cx| s.copy_page(cx)))
            })
            .on_action(|_: &crate::FullScreen, w, _| w.toggle_fullscreen())
            .on_action(cx.listener(|s, _: &crate::ZoomIn, _, cx| s.zoom(1.25, cx)))
            .on_action(cx.listener(|s, _: &crate::ZoomOut, _, cx| s.zoom(0.8, cx)))
            .on_action(cx.listener(|s, _: &crate::Fit, _, cx| s.zoom(0., cx)))
            .on_action(cx.listener(|s, _: &crate::Undo, w, cx| {
                if s.picking() {
                    s.restore_selection(false, w, cx)
                } else {
                    s.edit(editor::Edit::Undo, cx)
                }
            }))
            .on_action(cx.listener(|s, _: &crate::Redo, w, cx| {
                if s.picking() {
                    s.restore_selection(true, w, cx)
                } else {
                    s.edit(editor::Edit::Redo, cx)
                }
            }))
    }

    pub(super) fn bind_pointer(&self, root: Stateful<Div>, cx: &mut Cx) -> Stateful<Div> {
        let root = self.sidebar_drag(root, cx);
        root.on_drop(cx.listener(move |s, files: &ExternalPaths, w, cx| {
            if !s.signed_in || s.overlay.is_some() || s.picking() {
                return;
            }
            let paths = files.paths().to_vec();
            if s.browsing() {
                s.upload(paths, cx)
            } else {
                s.add_pdfs(paths, w, cx)
            }
        }))
    }
}
