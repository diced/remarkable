use super::*;

impl Workspace {
    // Only abandon the open from this view. A newer export, recovery or PDF
    // job can use the same workspace worker while the library is visible.
    pub(in crate::workspace) fn cancel_library_open(&mut self) {
        if self.library.opening_ticket.take() == Some(self.work_id) && self.worker.is_some() {
            self.cancel();
        }
    }

    pub(in crate::workspace) fn change_search(&mut self, query: String, cx: &mut Cx) {
        if query == self.library.location.query {
            return;
        }
        self.cancel_library_open();
        let v = &mut self.library;
        let filtered = v.location.filtered();
        let previous = std::mem::replace(&mut v.location.query, query);
        let previous = search_text(previous.trim());
        let next = search_text(v.location.query.trim());
        if next == previous {
            cx.notify();
            return;
        }
        v.location.filters_changed(filtered);
        v.clear_selection();
        // Refining a search can only remove hits. Keep the existing order
        // and skip a catalog scan until the scope or query broadens.
        let session = self.session.read(cx);
        if !previous.is_empty()
            && next.contains(&previous)
            && self.catalog_revision == session.revision
            && !v.offline_changed(session)
        {
            let matches = word_filter(&next);
            v.rows.retain(|&i| matches(&v.index.labels[i].text));
        } else {
            self.rebuild(cx);
        }
        cx.notify();
    }

    pub(in crate::workspace) fn rebuild(&mut self, cx: &App) {
        let session = self.session.read(cx);
        let Some((lib, index)) = session.indexed_library() else {
            return;
        };
        let v = &mut self.library;
        let selected = v.selected.len();
        v.set_index(&lib.docs, index);
        v.title = if let Some((_, title, _)) = PLACES.iter().find(|(id, _, _)| *id == v.location.id)
        {
            (*title).into()
        } else {
            let folder = &lib.docs[v.index.folder_index[&v.location.id]];
            if folder.trash {
                format!("Trash / {}", path(folder))
            } else {
                path(folder)
            }
        };
        v.sort = session.prefs.sort_order(v.in_recents());
        let rows = v.visible_rows(&lib.docs, session);
        // During a cache recheck no stale selection can be acted on. Restore
        // only the IDs still present under the current filters once verified.
        let mut restoring = false;
        if v.location.id == OFFLINE {
            if v.offline_revision.is_none() && session.offline.checking() {
                if !v.selected.is_empty() {
                    v.offline_selection = std::mem::take(&mut v.selected);
                }
            } else if !v.offline_selection.is_empty() {
                v.selected = std::mem::take(&mut v.offline_selection);
                restoring = true;
            }
        }
        v.set_rows(&lib.docs, rows);
        if restoring {
            v.scroll_to_cursor();
        }
        if let Some(Overlay::Operation(request)) = &mut self.overlay {
            request.update_choices(v, self.value.read(cx).value());
        }
        if selected != v.selected.len() && matches!(self.overlay, Some(Overlay::Context(_))) {
            self.overlay = None;
        }
    }

    fn navigate(&mut self, mut dest: Location, cx: &mut Cx) -> Location {
        let v = &mut self.library;
        let restore = dest.return_to.take();
        if v.selected.len() == 1 {
            v.location.return_to = v.selected.iter().next().cloned();
        }
        v.clear_selection();
        self.search
            .update(cx, |f, cx| f.set(dest.query.clone(), cx));
        let old = std::mem::replace(&mut v.location, dest);
        self.rebuild(cx);
        if let Some(id) = restore {
            self.select_id(&id, cx);
        }
        if let Some(lib) = self.session.read(cx).library() {
            self.library.reveal_location(&lib.docs);
        }
        cx.notify();
        old
    }

    pub(in crate::workspace) fn visit(&mut self, id: String, cx: &mut Cx) {
        let trash = match id.as_str() {
            TRASH => true,
            "" | RECENT | FAVORITES | OFFLINE => false,
            _ => {
                let Some(&index) = self.library.index.folder_index.get(&id) else {
                    return;
                };
                let Some(lib) = self.session.read(cx).library() else {
                    return;
                };
                lib.docs[index].trash
            }
        };
        let loc = &self.library.location;
        let changed = loc.id != id || loc.filter != 0 || !loc.query.is_empty();
        let mut destination = Location {
            id,
            trash,
            ..Default::default()
        };
        if loc.id == destination.id && loc.filtered() {
            destination.before_filter = loc.before_filter;
            destination.restore_position();
        }
        let old = self.navigate(destination, cx);
        self.cancel_library_open();
        if changed {
            let v = &mut self.library;
            if v.history.len() == 100 {
                v.history.remove(0);
            }
            v.history.push(old);
            v.forward.clear();
        }
    }

    pub(in crate::workspace) fn reveal_selected(&mut self, cx: &mut Cx) {
        if self.library.selected.len() == 1
            && let Some(id) = self.library.selected.iter().next()
        {
            self.reveal_in_parent(id.clone(), cx);
        }
    }

    pub(in crate::workspace) fn reveal_in_parent(&mut self, id: String, cx: &mut Cx) {
        let v = &self.library;
        let Some(doc) = self
            .session
            .read(cx)
            .library()
            .and_then(|lib| lib.find(&id))
        else {
            return;
        };
        let place = match v.index.folder_index.get(&doc.parent) {
            Some(&i) if v.docs[i].trash == doc.trash => doc.parent.clone(),
            _ if doc.trash => TRASH.into(),
            _ => String::new(),
        };
        self.visit(place, cx);
        self.select_id(&id, cx);
    }

    fn select_id(&mut self, id: &str, cx: &mut Cx) {
        let v = &self.library;
        if let Some(i) = v.rows.iter().position(|&i| v.docs[i].id == id) {
            self.choose(i, false, false, cx);
        }
    }

    pub(in crate::workspace) fn history(&mut self, next: bool, cx: &mut Cx) {
        let dest = if next {
            self.library.forward.pop()
        } else {
            self.library.history.pop()
        };
        if let Some(dest) = dest {
            self.cancel_library_open();
            let old = self.navigate(dest, cx);
            if next {
                self.library.history.push(old);
            } else {
                self.library.forward.push(old);
            }
        }
    }

    pub(super) fn show_library_menu(
        &mut self,
        overlay: Overlay,
        keyboard: bool,
        w: &mut Window,
        cx: &mut Cx,
    ) {
        self.cancel_library_open();
        w.focus(&self.focus, cx);
        self.overlay = Some(overlay);
        if keyboard {
            let owner = cx.weak_entity();
            w.on_next_frame(move |w, cx| {
                let _ = owner.update(cx, |s, cx| {
                    if matches!(s.overlay, Some(Overlay::Context(_) | Overlay::Filter(_))) {
                        s.step_focus(false, w, cx)
                    }
                });
            });
        }
        cx.notify();
    }

    pub(in crate::workspace) fn library_key(
        &mut self,
        e: &KeyDownEvent,
        w: &mut Window,
        cx: &mut Cx,
    ) -> bool {
        if !self.browsing() {
            return false;
        }
        let key = e.keystroke.key.as_str();
        let m = e.keystroke.modifiers;
        let searching = self.search.focus_handle(cx).is_focused(w);
        let list = self.focus.is_focused(w);
        if !list && !searching {
            return false;
        }
        let v = &self.library;
        if list && ((key == "f10" && m.shift) || key == "contextmenu") {
            if let Some(cursor) = v.cursor {
                let pos = {
                    let scroll = v.location.scroll.0.borrow();
                    let bounds = scroll.base_handle.bounds();
                    let y = bounds.top()
                        + scroll.base_handle.offset().y
                        + px((cursor + 1) as f32 * ROW_HEIGHT);
                    point(
                        (bounds.right() - px(dialogs::CONTEXT_WIDTH + 10.)).max(bounds.left()),
                        y.clamp(bounds.top(), bounds.bottom()),
                    )
                };
                self.show_library_menu(Overlay::Context(pos), true, w, cx);
            }
        } else if cfg!(windows) && list && m == Modifiers::alt() && key == "up" {
            self.reveal_in_parent(v.location.id.clone(), cx);
        } else if m.alt || (if cfg!(windows) { m.platform } else { m.control }) {
            return false;
        } else if searching {
            if m.secondary() || m.shift || !matches!(key, "enter" | "down" | "up") {
                return false;
            }
            if let Some(last) = v.rows.len().checked_sub(1) {
                w.focus(&self.focus, cx);
                self.choose(if key == "up" { last } else { 0 }, false, false, cx);
            }
        } else if m.secondary() {
            match key {
                "up" if !m.shift => self.reveal_in_parent(v.location.id.clone(), cx),
                "down" | "enter" if !m.shift && !e.is_held => {
                    self.activate(false, key == "enter", w, cx)
                }
                _ => return false,
            }
        } else {
            match key {
                "enter" | "space" if !e.is_held => self.activate(key == "space", false, w, cx),
                "f2" if !m.shift => self.operation(Operation::Rename, w, cx),
                "up" | "down" | "home" | "end" | "pageup" | "pagedown" => {
                    self.move_selection(key, m.shift, cx)
                }
                _ => return false,
            }
        }
        cx.stop_propagation();
        true
    }

    fn move_selection(&mut self, key: &str, shift: bool, cx: &mut Cx) {
        let v = &self.library;
        let page_size = {
            let scroll = v.location.scroll.0.borrow();
            (f32::from(scroll.base_handle.bounds().size.height) / ROW_HEIGHT) as usize
        };
        let Some(i) = list_target(key, v.cursor, v.rows.len(), page_size) else {
            return;
        };
        // A held Shift+Arrow at the boundary mustn't rebuild the same large range.
        if shift && v.cursor == Some(i) {
            return;
        }
        self.choose(i, false, shift, cx);
    }

    pub(super) fn choose(&mut self, i: usize, command: bool, shift: bool, cx: &mut Cx) {
        if i >= self.library.rows.len() {
            return;
        }
        if self.library.cursor != Some(i) || command || shift {
            self.cancel_library_open();
        }
        let v = &mut self.library;
        let doc = &v.docs[v.rows[i]];
        if shift {
            let anchor = *v.anchor.get_or_insert(i);
            if !command
                && v.contiguous
                && let Some(old) = v.cursor
            {
                // The intervals share their anchor. Touch only the changing
                // edge, even when Shift+Home crosses over to the other side.
                let edge = |end: usize| anchor.min(end)..anchor.max(end) + 1;
                let previous = edge(old);
                let next = edge(i);
                for pos in previous.start..next.start {
                    v.selected.remove(&v.docs[v.rows[pos]].id);
                }
                for pos in next.end..previous.end {
                    v.selected.remove(&v.docs[v.rows[pos]].id);
                }
                for pos in (next.start..previous.start).chain(previous.end..next.end) {
                    v.selected.insert(v.docs[v.rows[pos]].id.clone());
                }
            } else {
                if !command {
                    v.selected.clear();
                }
                for &index in &v.rows[anchor.min(i)..=anchor.max(i)] {
                    v.selected.insert(v.docs[index].id.clone());
                }
            }
            v.cursor = Some(i);
        } else if command && v.selected.remove(&doc.id) {
            v.anchor = v.anchor.filter(|&a| a != i);
            v.cursor = v.cursor.filter(|&c| c != i);
            v.repair_cursor();
        } else {
            if !command {
                v.selected.clear();
            }
            v.selected.insert(doc.id.clone());
            v.anchor = Some(i);
            v.cursor = Some(i);
        }
        v.contiguous = !command;
        v.location.scroll.scroll_to_item(i, ScrollStrategy::Nearest);
        cx.notify()
    }

    pub(in crate::workspace) fn activate(
        &mut self,
        quick: bool,
        other: bool,
        w: &mut Window,
        cx: &mut Cx,
    ) {
        let v = &self.library;
        let Some(doc) = v
            .cursor
            .and_then(|i| v.row(i))
            .filter(|d| v.selected.contains(&d.id))
            .or_else(|| v.selected_rows().next())
        else {
            return;
        };
        w.focus(&self.focus, cx);
        if doc.kind == "folder" {
            self.visit(doc.id.clone(), cx);
        } else if other {
            self.open_in_window(quick_open::Destination::file(doc), cx);
        } else {
            self.open_doc(doc.id.clone(), quick, cx)
        }
    }

    pub(super) fn open_in_window(&mut self, target: quick_open::Destination, cx: &mut Cx) {
        // The active window must be back in GPUI before it can position a sibling.
        let session = self.session.clone();
        let generation = self.generation;
        let owner = cx.weak_entity();
        cx.defer(move |cx| {
            if session.read(cx).generation == generation
                && let Err(error) = crate::open_window(session, cx)
                    .and_then(|window| window.update(cx, |s, _, cx| target.open(s, cx)))
            {
                let _ = owner.update(cx, |s, cx| {
                    s.error = Some(error.to_string());
                    cx.notify();
                });
            }
        });
    }
}
