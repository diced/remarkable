use super::*;

const VISIBLE_FOLDERS: usize = 9;

fn destination(index: &crate::session::Index, row: usize) -> (&str, &str) {
    let folder = &index.folders[row];
    (&folder.id, &folder.label)
}

impl EditRequest {
    fn page_size(&self) -> usize {
        if self.searchable {
            VISIBLE_FOLDERS - 2
        } else {
            VISIBLE_FOLDERS
        }
    }
    // The menu and keyboard share one list for this selection. Rebuild when
    // the library changes, keeping the chosen folder by identity, not row.
    pub(in crate::workspace) fn update_choices(&mut self, library: &LibraryView, query: &str) {
        if !matches!(self.op, Operation::Move | Operation::Restore) {
            return;
        }
        let common = self
            .targets
            .first()
            .map(|d| d.parent.as_str())
            .filter(|parent| {
                self.op == Operation::Move && self.targets.iter().all(|d| d.parent == *parent)
            });
        let moving_folders = self.targets.iter().any(|d| d.kind == "folder");
        let mut blocked = moving_folders.then(|| library.selected_branches());
        self.eligible = (0..library.index.folders.len())
            .filter(|&row| {
                let (id, _) = destination(&library.index, row);
                Some(id) != common && blocked.as_mut().is_none_or(|check| !check(id))
            })
            .collect();
        self.searchable |= self.eligible.len() > VISIBLE_FOLDERS;
        self.filter_folders(&library.index, query, false);
    }

    pub(in crate::workspace) fn edited(&mut self, index: &crate::session::Index, value: &str) {
        self.error = None;
        if self.searchable {
            self.destinations = UniformListScrollHandle::new();
            self.filter_folders(index, value, true);
        }
    }

    fn filter_folders(&mut self, index: &crate::session::Index, query: &str, edited: bool) {
        let query = search_text(query.trim());
        self.choices = if query.is_empty() {
            self.eligible.clone()
        } else {
            let matches = crate::workspace::library::word_filter(&query);
            self.eligible
                .iter()
                .copied()
                .filter(|&row| matches(&index.folders[row].search))
                .collect()
        };
        self.cursor = self.destination.as_ref().and_then(|dest| {
            self.choices
                .iter()
                .position(|&row| destination(index, row) == (dest.0.as_str(), dest.1.as_str()))
        });
        if let Some(position) = self.cursor {
            self.destinations
                .scroll_to_item(position, ScrollStrategy::Nearest);
        } else if self.destination.take().is_some() && !edited {
            self.error = Some("The destination changed. Choose a folder again.".into());
        }
        // Only the user's typing may select a sole match. A remote refresh
        // cannot silently choose a different destination for a pending move.
        if edited && !query.is_empty() && self.choices.len() == 1 {
            self.select_folder(index, 0);
        }
    }

    fn select_folder(&mut self, index: &crate::session::Index, position: usize) {
        let Some(&row) = self.choices.get(position) else {
            return;
        };
        let (id, name) = destination(index, row);
        self.destination = Some((id.to_owned(), name.to_owned()));
        self.cursor = Some(position);
        self.error = None;
        self.destinations
            .scroll_to_item(position, ScrollStrategy::Nearest);
    }
}

impl Workspace {
    pub(in crate::workspace) fn destination_key(&mut self, e: &KeyDownEvent, cx: &mut Cx) -> bool {
        let Some(Overlay::Operation(request)) = &mut self.overlay else {
            return false;
        };
        let key = e.keystroke.key.as_str();
        let m = &e.keystroke.modifiers;
        if !matches!(request.op, Operation::Move | Operation::Restore)
            || m.control
            || m.alt
            || m.platform
        {
            return false;
        }
        let Some(next) = list_target(
            key,
            request.cursor,
            request.choices.len(),
            request.page_size(),
        ) else {
            return false;
        };
        request.select_folder(&self.library.index, next);
        cx.notify();
        true
    }

    pub(super) fn folder_choices(&self, request: &EditRequest, cx: &mut Cx) -> Div {
        let p = self.palette;
        let locations = request.choices.clone();
        let index = self.library.index.clone();
        if request.eligible.is_empty() {
            return column().child(label("There are no other folders to move to.", p));
        }
        let cursor = request.cursor;
        let height = request.eligible.len().min(request.page_size()) as f32 * 27.;
        if locations.is_empty() {
            return column()
                .h(px(height))
                .items_center()
                .justify_center()
                .child(label("No matching folders", p));
        }
        let folders = uniform_list(
            "destinations",
            locations.len(),
            cx.processor(move |_, range: std::ops::Range<usize>, _, cx| {
                range
                    .map(|i| {
                        let (id, name) = destination(&index, locations[i]);
                        let active = cursor == Some(i);
                        let id = id.to_owned();
                        let name = name.to_owned();
                        row()
                            .id(SharedString::from(format!("pick-{id}")))
                            .role(Role::ListBoxOption)
                            .aria_label(name.clone())
                            .aria_selected(active)
                            .aria_position_in_set(i + 1)
                            .aria_size_of_set(locations.len())
                            .when(active, |s| s.bg(rgb(p.selection)))
                            .h(px(27.))
                            .w_full()
                            .pl(px(6.))
                            .pr(px(12.))
                            .rounded(px(4.))
                            .cursor_pointer()
                            .gap(px(6.))
                            .hover(move |s| s.bg(rgb(p.hover)))
                            .child(icon("Folder", 15., p.accent))
                            .child(
                                div()
                                    .id("destination-path")
                                    .flex_1()
                                    .min_w_0()
                                    .truncate()
                                    .child(name.clone())
                                    .tooltip({
                                        let path = name.clone();
                                        move |_, cx| cx.new(|_| Tip(path.clone(), p)).into()
                                    }),
                            )
                            .when(active, |s| s.child(icon("Check", 14., p.accent)))
                            .on_click(cx.listener(move |s, _, _, cx| {
                                if let Some(Overlay::Operation(request)) = &mut s.overlay
                                    && request.choices.get(i).is_some_and(|&row| {
                                        destination(&s.library.index, row)
                                            == (id.as_str(), name.as_str())
                                    })
                                {
                                    request.select_folder(&s.library.index, i);
                                    cx.notify();
                                }
                            }))
                    })
                    .collect()
            }),
        );
        scroll_list("destination-scroll", folders, &request.destinations, p).h(px(height))
    }
}
