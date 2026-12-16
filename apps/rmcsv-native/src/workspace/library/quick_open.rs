mod view;
use super::*;

const VISIBLE_ROWS: usize = 6;
const LIMIT: usize = 100;

#[derive(Clone)]
struct Destination {
    id: Arc<str>,
    page: Option<Arc<handwriting::Hit>>,
}

impl Destination {
    fn file(doc: &Document) -> Self {
        Self {
            id: doc.id.as_str().into(),
            page: None,
        }
    }

    fn same(&self, other: &Self) -> bool {
        self.id == other.id
            && match (&self.page, &other.page) {
                (None, None) => true,
                (Some(a), Some(b)) => a.page == b.page && a.revision == b.revision,
                _ => false,
            }
    }
}

#[derive(Default)]
pub(in crate::workspace) struct QuickOpen {
    pub restore: Option<FocusHandle>,
    pub(in crate::workspace) ink: InkSearch,
    docs: Arc<[Document]>,
    cursor: Option<usize>,
    scroll: UniformListScrollHandle,
    rows: Vec<Destination>,
    files: Vec<Destination>,
    strong: usize,
    query: String,
    candidates: Vec<usize>,
    too_long: bool,
}

fn available(doc: &Document) -> bool {
    !doc.trash && !doc.inherited_trash
}

fn suggestions(v: &LibraryView, recent: &[String]) -> Vec<usize> {
    let mut hits: Vec<_> = recent
        .iter()
        .filter_map(|id| {
            let index = v.docs.binary_search_by(|d| d.id.cmp(id)).ok()?;
            available(&v.docs[index]).then_some(index)
        })
        .take(VISIBLE_ROWS)
        .collect();
    for pinned in [true, false] {
        for &i in &v.index.by_name {
            if hits.len() == VISIBLE_ROWS {
                return hits;
            }
            let doc = &v.docs[i];
            if doc.pinned == pinned && available(doc) && !hits.contains(&i) {
                hits.push(i);
            }
        }
    }
    hits
}

impl QuickOpen {
    // Keep the full set of candidates in natural name order. The visible
    // results are capped, but a more specific query can surface any candidate.
    fn rank(&mut self, v: &LibraryView, input: &str, narrowed: bool) {
        self.files.clear();
        self.strong = 0;
        self.too_long = input.len() > 1024 || input.split_whitespace().nth(32).is_some();
        if self.too_long {
            self.candidates.clear();
            return;
        }
        if !narrowed {
            self.candidates.clone_from(&v.index.by_name);
        }
        let lowercase = input.to_lowercase();
        let input = lowercase.as_str();
        let terms: Vec<_> = input.split_whitespace().collect();
        let mut buckets: [Vec<usize>; 6] = Default::default();
        self.candidates.retain(|&i| {
            let doc = &v.docs[i];
            if !available(doc) {
                return false;
            }
            let label = &v.index.labels[i];
            if !terms.iter().all(|term| label.contains(term)) {
                return false;
            }
            // The cached label starts with the title, followed by the folder path.
            let title_len = if doc.title.is_ascii() {
                doc.title.len()
            } else {
                doc.title.to_lowercase().len()
            };
            let title = &label[..title_len];
            let rank = match title.find(input) {
                Some(0) if title.len() == input.len() => usize::from(doc.kind == "folder"),
                Some(0) => 2,
                Some(pos) if title[..pos].ends_with(|c: char| !c.is_alphanumeric()) => 3,
                Some(_) => 4,
                None if terms.iter().all(|term| title.contains(term)) => 4,
                None => 5,
            };
            if buckets[rank].len() < LIMIT {
                buckets[rank].push(i);
            }
            true
        });
        self.strong = buckets[..4].iter().map(Vec::len).sum::<usize>().min(LIMIT);
        self.files.extend(
            buckets
                .into_iter()
                .flatten()
                .take(LIMIT)
                .map(|i| Destination::file(&v.docs[i])),
        );
    }

    // Reuse the selected destination even when asynchronous matches move the row.
    fn merge(&mut self, selected: Option<Destination>) {
        let (names, other) = self.files.split_at(self.strong);
        let pages = |possible| {
            self.ink
                .progress
                .hits
                .iter()
                .filter(move |hit| hit.approximate == possible)
                .map(|hit| Destination {
                    id: hit.book.clone(),
                    page: Some(hit.clone()),
                })
        };
        self.rows.clear();
        self.rows.extend(names.iter().cloned());
        self.rows.extend(pages(false));
        self.rows.extend(other.iter().cloned());
        self.rows.extend(pages(true));
        let row = match selected {
            Some(target) => self.rows.iter().position(|entry| entry.same(&target)),
            None => (!self.rows.is_empty()).then_some(0),
        };
        if row != self.cursor {
            self.select(row);
        }
    }

    fn selection(&self) -> Option<&Destination> {
        self.rows.get(self.cursor?)
    }

    fn document(&self, target: &Destination) -> Option<&Document> {
        let index = self
            .docs
            .binary_search_by(|d| d.id.as_str().cmp(&target.id))
            .ok()?;
        self.docs.get(index)
    }

    fn selected_file(&self) -> Option<&Document> {
        self.selection()
            .filter(|t| t.page.is_none())
            .and_then(|t| self.document(t))
    }

    fn select(&mut self, row: Option<usize>) {
        self.cursor = row;
        if let Some(i) = row {
            self.scroll.scroll_to_item(i, ScrollStrategy::Nearest);
        }
    }

    pub(in crate::workspace) fn clear_index(&mut self) {
        let selected = self.selection().cloned();
        self.ink.discard_index();
        self.merge(selected);
    }
}

fn targets(docs: &[Document]) -> impl Iterator<Item = (&str, u64)> {
    docs.iter()
        .filter(|doc| handwriting::searchable(doc))
        .map(|doc| (doc.id.as_str(), doc.content_revision))
}

impl QuickOpen {
    pub(in crate::workspace) fn sync(
        &mut self,
        v: &LibraryView,
        session: &Entity<Session>,
        input: &str,
        cx: &mut Cx,
    ) {
        let input = input.trim();
        let refresh = !Arc::ptr_eq(&self.docs, &v.docs);
        let changed = input != self.query;
        let resume =
            !self.ink.busy() && !self.ink.progress.done && !input.is_empty() && !self.too_long;
        if !refresh && !changed && !resume {
            return;
        }
        let selected = if changed {
            None
        } else {
            self.selection().cloned()
        };
        if refresh || changed {
            if refresh && !targets(&self.docs).eq(targets(&v.docs)) {
                self.ink = InkSearch::default();
            }
            if input.is_empty() {
                self.files = suggestions(v, &session.read(cx).prefs.recents)
                    .into_iter()
                    .map(|i| Destination::file(&v.docs[i]))
                    .collect();
                self.strong = self.files.len();
                self.too_long = false;
                self.candidates.clear();
            } else {
                let narrowed = !refresh
                    && !self.too_long
                    && !self.query.is_empty()
                    && input.starts_with(&self.query)
                    && self.query.is_ascii();
                self.rank(v, input, narrowed);
            }
            self.docs = v.docs.clone();
            self.query = input.to_string();
            if changed {
                self.scroll = UniformListScrollHandle::new();
            }
        }
        self.update_ink(v, session, cx);
        self.merge(selected);
    }

    pub(in crate::workspace) fn refresh(
        &mut self,
        v: &LibraryView,
        session: &Entity<Session>,
        cx: &mut Cx,
    ) {
        if !Arc::ptr_eq(&self.docs, &v.docs) {
            self.sync(v, session, &self.query.clone(), cx);
        }
    }

    fn update_ink(&mut self, v: &LibraryView, session: &Entity<Session>, cx: &mut Cx) {
        self.ink.update(
            if self.too_long { "" } else { &self.query },
            session,
            || {
                let books = v
                    .index
                    .by_name
                    .iter()
                    .map(|&i| &v.docs[i])
                    .filter(|doc| handwriting::searchable(doc))
                    .map(|doc| handwriting::Target {
                        id: doc.id.as_str().into(),
                        revision: doc.content_revision,
                        open: None,
                    })
                    .collect();
                handwriting::Scope::Library(books)
            },
            Workspace::handwriting_results,
            cx,
        );
    }
}

impl Workspace {
    pub(in crate::workspace) fn can_quick_open(&self) -> bool {
        self.signed_in
            && self.overlay.is_none()
            && self.picker.is_none()
            && !self.editing
            && self.worker.is_none()
            && self.pending_output.is_none()
            && self.pending_exit.is_none()
    }

    pub(in crate::workspace) fn quick_open(&mut self, w: &mut Window, cx: &mut Cx) {
        if !self.can_quick_open() {
            return;
        }
        let query = if let Some(r) = &self.reader {
            r.find
                .as_ref()
                .map(|find| find.field.read(cx).value())
                .unwrap_or("")
        } else {
            self.search.read(cx).value()
        }
        .to_owned();
        let mut picker = QuickOpen {
            restore: w.focused(cx),
            ..Default::default()
        };
        self.pause_page_ink();
        picker.sync(&self.library, &self.session, &query, cx);
        self.value.update(cx, |field, cx| {
            field.placeholder("Search files, folders and handwriting…", cx);
            field.select_text(query, cx);
        });
        self.overlay = Some(Overlay::QuickOpen(Box::new(picker)));
        w.focus(&self.value.focus_handle(cx), cx);
        cx.notify();
    }

    fn open_match(
        &mut self,
        target: &Destination,
        modifiers: Modifiers,
        w: &mut Window,
        cx: &mut Cx,
    ) {
        let id = target.id.as_ref();
        let Some(doc) = self
            .session
            .read(cx)
            .library()
            .and_then(|lib| lib.find(id))
            .filter(|d| available(d))
        else {
            self.dismiss(w, cx);
            return;
        };
        if let Some(page) = &target.page {
            let current = handwriting::searchable(doc) && doc.content_revision == page.revision;
            self.dismiss(w, cx);
            if current {
                w.focus(&self.focus, cx);
                self.open_handwriting(page.clone(), cx);
            } else {
                self.error =
                    Some("The document changed. Search again for the current page.".into());
            }
            return;
        }
        let folder = doc.kind == "folder";
        self.dismiss(w, cx);
        if !self.can_quick_open() {
            return;
        }
        if !folder && modifiers.secondary() {
            self.open_in_window(id.to_owned(), cx);
            return;
        }
        w.focus(&self.focus, cx);
        if modifiers.shift || folder {
            if self.reader.is_some() {
                self.leave_reader(cx);
            }
            if modifiers.shift {
                self.reveal_in_parent(id.to_owned(), cx);
            } else {
                self.visit(id.to_owned(), cx);
            }
        } else if self.reader.as_ref().is_none_or(|r| r.id != id || r.quick) {
            self.open_doc(id.to_owned(), false, cx);
        }
    }

    pub(in crate::workspace) fn quick_open_key(
        &mut self,
        e: &KeyDownEvent,
        w: &mut Window,
        cx: &mut Cx,
    ) -> bool {
        let Some(Overlay::QuickOpen(picker)) = &mut self.overlay else {
            return false;
        };
        if !self.value.focus_handle(cx).is_focused(w) {
            return false;
        }
        let key = e.keystroke.key.as_str();
        let m = e.keystroke.modifiers;
        if key == "enter" && !m.alt {
            if let Some(target) = picker.selection().cloned() {
                self.open_match(&target, m, w, cx);
            }
        } else if !m.modified()
            && let Some(next) = list_target(key, picker.cursor, picker.rows.len(), VISIBLE_ROWS)
        {
            picker.select(Some(next));
            cx.notify();
        } else {
            return false;
        }
        cx.stop_propagation();
        true
    }

    fn handwriting_results(&mut self, progress: handwriting::Progress, cx: &mut Cx) {
        let Some(Overlay::QuickOpen(picker)) = &mut self.overlay else {
            return;
        };
        if progress.query != picker.ink.progress.query {
            return;
        }
        let selected = picker.selection().cloned();
        let new_hits = picker.ink.progress.hits.len() != progress.hits.len();
        picker.ink.progress = progress;
        if new_hits {
            picker.merge(selected);
        }
        cx.notify();
    }
}
