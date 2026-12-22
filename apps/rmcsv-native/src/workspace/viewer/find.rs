mod highlights;
mod index;
mod view;

use super::*;
pub(super) use highlights::ink_anchor;
use index::{Index, Results};
use tokio::sync::watch;
use tokio_util::sync::CancellationToken;

pub(super) const WIDTH: f32 = 230.;

pub(in crate::workspace) struct Find {
    pub(in crate::workspace) field: Field,
    _edits: Subscription,
    query: watch::Sender<String>,
    _worker: Task<()>,
    results: Option<Results>,
    has_ink: bool,
    include_ink: bool,
    ink: InkSearch,
    pages: Vec<usize>,
    message: Option<&'static str>,
    scroll: UniformListScrollHandle,
    pending: Option<bool>,
    current: Option<usize>,
}

impl Find {
    fn new(doc: &Arc<Book>, field: Field, runtime: tokio::runtime::Handle, cx: &mut Cx) -> Self {
        let has_ink = doc.has_handwriting_candidates();
        let doc = Arc::downgrade(doc);
        let edits = cx.subscribe(&field, |s, field, _: &field::Edited, cx| {
            if let Some(find) = s.find_mut()
                && find.edit(field.read(cx).value())
            {
                s.search_page_ink(cx);
                cx.notify();
            }
        });
        let (query, mut latest) = watch::channel(String::new());
        let worker = cx.spawn(async move |owner, cx| {
            let stop = CancellationToken::new();
            let _cancel = stop.clone().drop_guard();
            let mut index = None;
            while latest.changed().await.is_ok() {
                if latest.borrow().is_empty() {
                    continue;
                }
                // Typing during extraction replaces the pending query without
                // reparsing the document or queueing a job for each character.
                if index.is_none() {
                    let Some(book) = doc.upgrade() else { break };
                    let token = stop.clone();
                    let built = runtime
                        .spawn_blocking(move || Index::build(&book, &token))
                        .await;
                    let Ok(data) = built else {
                        let _ = owner.update(cx, |s, cx| s.find_finished(None, cx));
                        continue;
                    };
                    index = Some(Arc::new(data));
                } else {
                    cx.background_executor()
                        .timer(Duration::from_millis(85))
                        .await;
                }
                let query = latest.borrow_and_update().clone();
                if query.is_empty() {
                    continue;
                }
                let data = index.as_ref().unwrap().clone();
                let request = latest.clone();
                let result = runtime
                    .spawn_blocking(move || {
                        data.search(&query, || request.has_changed().unwrap_or(true))
                    })
                    .await
                    .ok();
                if latest.has_changed().unwrap_or(true) {
                    continue;
                }
                if owner
                    .update(cx, |s, cx| s.find_finished(result, cx))
                    .is_err()
                {
                    break;
                }
            }
        });
        Self {
            field,
            _edits: edits,
            query,
            _worker: worker,
            results: None,
            has_ink,
            include_ink: has_ink,
            ink: InkSearch::default(),
            pages: Vec::new(),
            message: None,
            scroll: UniformListScrollHandle::new(),
            pending: None,
            current: None,
        }
    }

    fn edit(&mut self, text: &str) -> bool {
        // Keep the active result when capitalization or spacing changes.
        let text = text.trim();
        let query = (text.len() <= 1024).then(|| index::normalize(text).to_lowercase());
        if self.message.is_none() && query.as_ref() == Some(&*self.query.borrow()) {
            return false;
        }
        self.pending = None;
        self.current = None;
        self.results = None;
        self.pages.clear();
        self.scroll = UniformListScrollHandle::new();
        self.message = query.is_none().then_some("Use a shorter search");
        self.query.send_replace(query.unwrap_or_default());
        true
    }

    fn merge(&mut self) {
        self.pages.clear();
        if let Some(results) = &self.results {
            self.pages.extend(results.hits.iter().map(|h| h.page));
        }
        let ink = &self.ink.progress.hits;
        let merge = !self.pages.is_empty() && !ink.is_empty();
        self.pages.extend(ink.iter().map(|h| h.page));
        // Each index is already in page order with one result per page.
        if merge {
            self.pages.sort_unstable();
            self.pages.dedup();
        }
    }

    pub(in crate::workspace) fn coverage_warning(&self) -> Option<&str> {
        if self.include_ink && (self.ink.progress.partial || self.ink.progress.warning.is_some()) {
            return Some(
                self.ink
                    .progress
                    .warning
                    .unwrap_or("Some handwriting couldn’t be read."),
            );
        }
        self.results
            .as_ref()
            .and_then(|r| r.warning.as_deref())
            .or(self.message.filter(|_| !self.pages.is_empty()))
    }

    pub(in crate::workspace) fn matching_pages(&self) -> &[usize] {
        &self.pages
    }

    pub(in crate::workspace) fn busy(&self) -> bool {
        self.ink.busy()
            || self.results.is_none() && self.message.is_none() && !self.query.borrow().is_empty()
    }

    fn next(&mut self, page: usize, backwards: bool) -> Option<usize> {
        let hits = &self.pages;
        if hits.is_empty() {
            if self.busy() {
                self.pending = Some(backwards);
            }
            return None;
        }
        self.pending = None;
        let at = hits.partition_point(|&p| p < page);
        let same = hits.get(at) == Some(&page);
        Some(if same && self.current != Some(page) {
            at
        } else if backwards {
            at.checked_sub(1).unwrap_or(hits.len() - 1)
        } else {
            (at + usize::from(same)) % hits.len()
        })
    }
}

impl Reader {
    // Keep collecting matches, but let a manual move supersede Enter/F3
    // and any highlight that hasn't scrolled into view yet.
    pub(super) fn cancel_match_jump(&mut self) {
        self.pending_match = None;
        if let Some(find) = &mut self.find {
            find.pending = None;
        }
    }

    pub(super) fn restore_find(
        &mut self,
        previous: &mut Reader,
        runtime: tokio::runtime::Handle,
        cx: &mut Cx,
    ) {
        let Some(find) = previous.find.take() else {
            return;
        };
        if self.doc.pages.is_empty() {
            return;
        }
        // An existing index owns only text. It can survive a metadata update
        // without keeping the old PDF alive. Rebuild against changed sheets.
        self.find = Some(
            if Arc::ptr_eq(&self.doc, &previous.doc)
                || self.content_revision == previous.content_revision && find.results.is_some()
            {
                find
            } else {
                let mut fresh = Find::new(&self.doc, find.field, runtime, cx);
                fresh.include_ink = fresh.has_ink && (find.include_ink || !find.has_ink);
                let query = fresh.field.read(cx).value();
                fresh.edit(query);
                fresh
            },
        );
    }
}

impl Workspace {
    fn find_mut(&mut self) -> Option<&mut Find> {
        self.reader.as_mut()?.find.as_mut()
    }

    pub(in crate::workspace) fn open_find(&mut self, w: &mut Window, cx: &mut Cx) {
        let Some(reader) = &mut self.reader else {
            return;
        };
        if reader.doc.pages.is_empty() {
            return;
        }
        reader.quick_match = None;
        let find = reader.find.get_or_insert_with(|| {
            let runtime = self.session.read(cx).runtime.clone();
            let field = cx.new(|cx| TextInput::new("Find in document", false, self.appearance, cx));
            Find::new(&reader.doc, field, runtime, cx)
        });
        w.focus(&find.field.focus_handle(cx), cx);
        find.field.update(cx, |field, cx| field.select_all(w, cx));
        cx.notify();
    }

    pub(super) fn close_find(&mut self, w: &mut Window, cx: &mut Cx) {
        if let Some(r) = &mut self.reader {
            r.find = None;
            r.pending_match = None;
            r.quick_match = None;
        }
        w.focus(&self.focus, cx);
        cx.notify();
    }

    fn find_finished(&mut self, results: Option<Results>, cx: &mut Cx) {
        let Some(find) = self.find_mut() else { return };
        find.message = results.is_none().then_some("Couldn’t search typed text");
        find.results = results;
        self.merge_matches(cx);
    }

    pub(in crate::workspace) fn search_page_ink(&mut self, cx: &mut Cx) {
        if self.previews.hidden
            || self.editing
            || self.picker.is_some()
            || matches!(&self.overlay, Some(Overlay::QuickOpen(_)))
        {
            self.pause_page_ink();
            return;
        }
        let Some(reader) = &mut self.reader else {
            return;
        };
        let Some(find) = &mut reader.find else {
            return;
        };
        let query = find.query.borrow().clone();
        if find.include_ink {
            find.ink.update(
                &query,
                &self.session,
                |_| {
                    handwriting::Scope::Current(handwriting::Target {
                        id: reader.id.as_str().into(),
                        revision: reader.content_revision,
                        open: Some(Arc::downgrade(&reader.doc)),
                    })
                },
                Self::page_ink_ready,
                cx,
            );
        } else {
            find.ink = InkSearch::default();
        }
        find.merge();
    }

    fn page_ink_ready(&mut self, progress: handwriting::Progress, cx: &mut Cx) {
        let Some(find) = self.find_mut() else { return };
        if !find.include_ink || find.ink.progress.query != progress.query {
            return;
        }
        if find.ink.receive(progress) || find.pending.is_some() {
            self.merge_matches(cx);
        } else {
            cx.notify();
        }
    }

    pub(in crate::workspace) fn discard_ink_results(&mut self) {
        if let Some(reader) = &mut self.reader {
            reader.quick_match = None;
            reader.cancel_match_jump();
            if let Some(find) = &mut reader.find {
                find.ink.discard_index();
                find.merge();
            }
        }
    }

    pub(in crate::workspace) fn pause_page_ink(&mut self) {
        if let Some(find) = self.find_mut() {
            find.ink.suspend();
        }
    }

    fn toggle_handwriting(&mut self, w: &mut Window, cx: &mut Cx) {
        let Some(find) = self.find_mut() else { return };
        find.include_ink = !find.include_ink;
        find.pending = None;
        w.focus(&find.field.focus_handle(cx), cx);
        self.search_page_ink(cx);
        cx.notify();
    }

    fn merge_matches(&mut self, cx: &mut Cx) {
        let Some(find) = self.find_mut() else { return };
        find.merge();
        if (!find.pages.is_empty() || !find.busy())
            && let Some(backwards) = find.pending.take()
            && self.picker.is_none()
            && !self.editing
            && self.overlay.is_none()
        {
            self.step_match(backwards, cx);
        }
        cx.notify();
    }

    fn step_match(&mut self, backwards: bool, cx: &mut Cx) {
        if let Some(r) = &mut self.reader
            && let Some(find) = &mut r.find
            && let Some(index) = find.next(r.page, backwards)
        {
            self.show_match(index, cx);
        }
    }

    fn show_match(&mut self, index: usize, cx: &mut Cx) {
        let Some(find) = self.find_mut() else { return };
        let Some(&page) = find.pages.get(index) else {
            return;
        };
        let Some(hit) = find.match_on(page) else {
            return;
        };
        let anchor = hit.anchor;
        find.pending = None;
        find.current = Some(page);
        find.scroll.scroll_to_item(index, ScrollStrategy::Nearest);
        self.jump(page, cx);
        if let Some(reader) = &mut self.reader {
            reader.pending_match = anchor;
        }
        cx.notify();
    }

    pub(in crate::workspace) fn find_key(
        &mut self,
        e: &KeyDownEvent,
        w: &mut Window,
        cx: &mut Cx,
    ) -> bool {
        if self.editing || self.picker.is_some() || self.overlay.is_some() {
            return false;
        }
        let key = e.keystroke.key.as_str();
        if key == "escape"
            && let Some(reader) = &self.reader
            && (reader.find.is_some() || reader.quick_match.is_some())
        {
            self.close_find(w, cx);
            cx.stop_propagation();
            return true;
        }
        let Some(find) = self.find_mut() else {
            return false;
        };
        if key == "f3" {
            self.step_match(e.keystroke.modifiers.shift, cx);
        } else if !find.field.focus_handle(cx).is_focused(w) || key == "tab" {
            return false;
        } else if matches!(key, "enter" | "up" | "down") {
            self.step_match(
                key == "up" || (key == "enter" && e.keystroke.modifiers.shift),
                cx,
            );
        } else {
            // Keep Space and page navigation keys out of the reader.
            return true;
        }
        cx.stop_propagation();
        true
    }
}
