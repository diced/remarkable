mod find;
mod history;
mod layout;
mod previews;
mod thumbnails;
mod toolbar;
mod view;

use super::*;
use crate::documents::Document as Book;
use layout::{GAP, Layout, SIDE};
const THUMBNAIL_RAIL: f32 = 126.;
pub(super) use previews::RenderCache;

pub(super) struct Reader {
    pub(super) doc: Arc<Book>,
    pub(super) id: String,
    pub(super) name: String,
    pub(super) page: usize,
    pub(super) quick: bool,
    rail: bool,
    pub(super) find: Option<find::Find>,
    zoom: f32, // 0 fits the page. Scale positive values from fit and negative ones from width.
    pages: ListState,
    thumbs: thumbnails::Thumbnails,
    history: history::History,
    horizontal: ScrollHandle,
    layout: Layout,
    widest: f32,
    pinch: Option<Point<Pixels>>,
    initial_offset: [f32; 2],
    pending_match: Option<Point<f32>>,
    quick_match: Option<Arc<handwriting::Hit>>,
    preview_settle: Option<Debounce>,
    pub(super) content_revision: u64,
    metadata_revision: u64,
}

impl Reader {
    pub(super) fn updated(&self, session: &Session) -> bool {
        session
            .library()
            .and_then(|lib| lib.find(&self.id))
            .is_some_and(|item| {
                item.content_revision != self.content_revision
                    || (item.metadata_revision != self.metadata_revision && self.doc.has_archive())
            })
    }

    fn position(&self) -> (usize, usize, Pixels, Pixels) {
        let top = self.pages.logical_scroll_top();
        (
            self.page,
            top.item_ix,
            top.offset_in_item,
            self.horizontal.offset().x,
        )
    }

    // Large flicks and pinches can obsolete a detailed raster before it's
    // painted. Keep displaying cached pixels and finish at the resting point.
    fn defer_detail(&mut self, cx: &mut Cx) {
        Debounce::schedule(
            &mut self.preview_settle,
            Duration::from_millis(64),
            cx,
            |s, cx| {
                if let Some(reader) = &mut s.reader {
                    reader.preview_settle = None;
                    cx.notify();
                }
            },
        );
    }

    fn new(
        book: Arc<Book>,
        item: Document,
        quick: bool,
        prefs: &crate::session::Preferences,
    ) -> Self {
        let n = book.pages.len();
        let saved = prefs
            .positions
            .get(&item.id)
            .and_then(|page| book.pages.iter().position(|p| &p.id == page));
        let initial_offset = saved
            .map(|_| prefs.page_offset(&item.id))
            .unwrap_or_default();
        let page = saved
            .or(book.initial)
            .or(item.last_opened_page)
            .unwrap_or(0)
            .min(n.saturating_sub(1));
        let pages = ListState::new(n, ListAlignment::Top, px(350.));
        let thumbs = thumbnails::Thumbnails::default();
        pages.scroll_to(ListOffset {
            item_ix: page,
            offset_in_item: px(0.),
        });
        thumbs.reveal(page, ScrollStrategy::Center);
        Self {
            id: item.id,
            name: item.title,
            quick,
            page,
            pages,
            thumbs,
            history: history::History::default(),
            content_revision: item.content_revision,
            metadata_revision: item.metadata_revision,
            rail: prefs.thumbnails,
            find: None,
            zoom: prefs.zoom.clamp(-6., 6.),
            widest: book
                .pages
                .iter()
                .map(|p| (p.width / p.height) as f32)
                .fold(0., f32::max),
            layout: Layout::default(),
            pinch: None,
            initial_offset,
            pending_match: None,
            quick_match: None,
            preview_settle: None,
            doc: book,
            horizontal: ScrollHandle::new(),
        }
    }
}

async fn read_book(
    client: crate::protocol::Client,
    id: String,
    draft_limit: Option<usize>,
    reconnecting: Option<tokio::sync::watch::Receiver<bool>>,
) -> Result<(u64, Document, Arc<Book>)> {
    let stop = client.cancellation();
    let _cancel = stop.clone().drop_guard();
    let limit = draft_limit.unwrap_or(usize::MAX);
    let mut opened = client.open_versioned(&id, limit).await;
    // Cached books open immediately. A miss during reconnect can retry once
    // against the refreshed library, as long as this open is still current.
    if opened
        .as_ref()
        .is_err_and(|e| e.is::<crate::protocol::NotCached>())
        && let Some(mut connected) = reconnecting
        && connected.wait_for(|online| *online).await.is_ok()
    {
        opened = client.open_versioned(&id, limit).await;
    }
    let (revision, item, files) = opened?;
    let book = tokio::task::spawn_blocking(move || {
        let check = || {
            anyhow::ensure!(!stop.is_cancelled(), "Opening cancelled.");
            Ok(())
        };
        match draft_limit {
            Some(room) => Book::open_for_editing_checked(&id, files, room, check),
            None => Book::open_for_reading_checked(&id, files, check),
        }
    })
    .await??;
    Ok((revision, item, Arc::new(book)))
}

// A refresh can overtake a slow open. Only a catalog at least as new as
// the result can supersede it. The protocol can advance before GPUI does.
fn current_book(
    library: Option<&crate::protocol::Library>,
    revision: u64,
    item: &Document,
    retry: bool,
) -> Result<Option<(u64, Document)>> {
    let library = library.context("The library is no longer open.")?;
    if revision > library.revision {
        return Ok(Some((revision, item.clone())));
    }
    let current = library
        .find(&item.id)
        .filter(|d| d.kind != "folder" && (!d.trash || item.trash))
        .context("This document is no longer available.")?;
    if item.content_revision != current.content_revision
        || item.metadata_revision != current.metadata_revision
        || item.kind != current.kind
    {
        anyhow::ensure!(retry, "The document changed. Try opening it again.");
        return Ok(None);
    }
    Ok(Some((library.revision, current.clone())))
}

impl Workspace {
    pub(super) fn open_library_book(
        &mut self,
        id: String,
        draft_limit: Option<usize>,
        retry: bool,
        done: impl FnOnce(&mut Self, (u64, Document, Arc<Book>), &mut Cx) + 'static,
        cx: &mut Cx,
    ) {
        let state = self.session.read(cx);
        let Some(client) = state.client.clone() else {
            return;
        };
        let generation = state.generation;
        let open = state
            .shared_book(&id)
            .filter(|(_, _, book)| draft_limit.is_none_or(|room| book.source_bytes() <= room));
        let reconnecting = self.session.update(cx, |s, cx| s.reconnecting(cx));
        self.task(
            if draft_limit.is_some() {
                "Opening pages…"
            } else {
                "Opening…"
            },
            async move {
                if let Some(open) = open {
                    return Ok(open);
                }
                read_book(client, id, draft_limit, reconnecting).await
            },
            move |s, (revision, item, book), cx| {
                let state = s.session.read(cx);
                if state.generation != generation {
                    return;
                }
                match current_book(state.library(), revision, &item, retry) {
                    Ok(Some((revision, item))) => done(s, (revision, item, book), cx),
                    Ok(None) => s.open_library_book(item.id, draft_limit, false, done, cx),
                    Err(error) => s.error = Some(error.to_string()),
                }
            },
            cx,
        );
        if draft_limit.is_none() && self.worker.is_some() && self.reader.is_none() && !self.editing
        {
            self.library.opening_ticket = Some(self.work_id);
        }
    }

    pub(super) fn open_doc(&mut self, id: String, quick: bool, cx: &mut Cx) {
        self.load_doc(id, quick, false, cx);
    }
    pub(super) fn load_doc(&mut self, id: String, quick: bool, export: bool, cx: &mut Cx) {
        self.load_at(id, quick, export, None, cx);
    }

    pub(super) fn open_handwriting(&mut self, hit: Arc<handwriting::Hit>, cx: &mut Cx) {
        if let Some(reader) = &self.reader
            && reader.id == hit.book.as_ref()
            && reader.content_revision == hit.revision
            && hit.page < reader.doc.pages.len()
        {
            self.show_handwriting(hit, cx);
            return;
        }
        self.load_at(hit.book.to_string(), false, false, Some(hit), cx);
    }

    fn show_handwriting(&mut self, hit: Arc<handwriting::Hit>, cx: &mut Cx) {
        self.jump(hit.page, cx);
        if let Some(reader) = &mut self.reader {
            reader.quick = false;
            reader.find = None;
            reader.pending_match = Some(find::ink_anchor(&hit));
            reader.quick_match = Some(hit);
            cx.notify();
        }
    }

    fn load_at(
        &mut self,
        id: String,
        quick: bool,
        export: bool,
        hit: Option<Arc<handwriting::Hit>>,
        cx: &mut Cx,
    ) {
        self.open_library_book(
            id,
            None,
            hit.is_none(),
            move |s, (revision, item, book), cx| {
                let id = item.id.clone();
                if let Some(hit) = &hit
                    && (item.content_revision != hit.revision
                        || hit.page >= book.pages.len()
                        || s.session
                            .read(cx)
                            .library()
                            .and_then(|lib| lib.find(&id))
                            .is_none_or(|current| {
                                current.trash
                                    || current.inherited_trash
                                    || current.pending
                                    || current.content_revision != hit.revision
                            }))
                {
                    s.error =
                        Some("The document changed. Search again for the current page.".into());
                    return;
                }
                let same_pages = s.reader.as_ref().is_some_and(|r| {
                    r.id == item.id && r.content_revision == item.content_revision
                });
                s.previews.clear(cx);
                let mut reader = s.session.update(cx, |state, cx| {
                    let doc = state.register_book(revision, &item, book);
                    let reader = Reader::new(doc, item, quick, &state.prefs);
                    state.record_open(id, cx);
                    reader
                });
                if let Some(previous) = &mut s.reader
                    && previous.id == reader.id
                {
                    let state = s.session.read(cx);
                    reader.restore_view(previous);
                    reader.restore_filter(previous, &state.prefs);
                    if same_pages {
                        reader.history = std::mem::take(&mut previous.history);
                        reader.quick_match = previous.quick_match.take();
                    }
                    if hit.is_none() {
                        reader.restore_find(previous, state.runtime.clone(), cx);
                    }
                }
                s.reader = Some(reader);
                if let Some(hit) = hit {
                    s.show_handwriting(hit, cx);
                } else {
                    s.search_page_ink(cx);
                }
                if export {
                    s.open_picker(true, cx)
                } else if s.picker.is_some() {
                    s.reloaded_archive(same_pages, cx)
                }
            },
            cx,
        );
    }
    fn record_page(&self, cx: &mut Cx) {
        let Some(reader) = &self.reader else { return };
        if let Some(page) = reader.doc.pages.get(reader.page) {
            self.session.update(cx, |s, cx| {
                if s.prefs
                    .record_position(&reader.id, &page.id, reader.page_offset())
                {
                    s.save_settings(cx);
                }
            });
        }
    }

    pub(super) fn leave_reader(&mut self, cx: &mut Cx) {
        if self.pending_output.is_some() {
            return;
        }
        self.previews.clear(cx);
        self.reader = None;
        self.cancel();
        if self.library.in_recents() && self.library.sort.is_none() {
            self.library.scroll_to_cursor();
        }
        cx.notify();
    }
    pub(super) fn reader_key(&mut self, e: &KeyDownEvent, cx: &mut Cx) {
        let Some(r) = &mut self.reader else { return };
        let page = r.page;
        let key = e.keystroke.key.as_str();
        let count = r.doc.pages.len();
        match key {
            "space" if r.quick => self.leave_reader(cx),
            "enter" if r.quick => {
                r.quick = false;
                cx.notify();
            }
            _ if r.doc.pages.is_empty() => return,
            "left" if page > 0 => self.go(page - 1, cx),
            "right" if page + 1 < count => self.go(page + 1, cx),
            "home" => self.jump(0, cx),
            "end" => self.jump(count - 1, cx),
            "up" | "down" | "pageup" | "pagedown" | "space" => {
                let previous = r.position();
                match key {
                    "up" | "down" => {
                        r.scroll(point(px(0.), px(if key == "up" { 48. } else { -48. })))
                    }
                    "space" => r.page_step(!e.keystroke.modifiers.shift),
                    _ => r.page_step(key == "pagedown"),
                }
                if previous == r.position() {
                    cx.stop_propagation();
                    return;
                }
                if e.is_held {
                    r.defer_detail(cx);
                }
                self.record_page(cx);
                cx.notify();
            }
            _ => return,
        }
        cx.stop_propagation();
    }

    pub(super) fn jump(&mut self, i: usize, cx: &mut Cx) {
        self.show_page(i, true, cx);
    }

    pub(super) fn go(&mut self, i: usize, cx: &mut Cx) {
        self.show_page(i, false, cx);
    }

    fn show_page(&mut self, i: usize, remember: bool, cx: &mut Cx) {
        let Some(reader) = self.reader.as_mut().filter(|r| i < r.doc.pages.len()) else {
            return;
        };
        let top = reader.pages.logical_scroll_top();
        if i == reader.page && top.item_ix == i && top.offset_in_item == px(0.) {
            return;
        }
        let scrolled = top.item_ix == i && top.offset_in_item > px(1.);
        if remember && (i != reader.page || scrolled) {
            reader.remember_jump();
        }
        reader.set_page(i);
        reader.pages.scroll_to(ListOffset {
            item_ix: i,
            offset_in_item: px(0.),
        });
        self.record_page(cx);
        cx.notify();
    }

    pub(super) fn zoom(&mut self, factor: f32, cx: &mut Cx) {
        if self.editing || self.overlay.is_some() || self.progress.is_some() {
            return;
        }
        if let Some(picker) = self.picker.as_mut() {
            if picker.menu.is_none() {
                picker.zoom(factor);
                cx.notify();
            }
            return;
        }
        self.reader_zoom(factor, None, cx);
    }

    fn reader_zoom(&mut self, factor: f32, pinch: Option<Point<Pixels>>, cx: &mut Cx) {
        let Some(r) = &mut self.reader else { return };
        if factor == 1. {
            return;
        }
        let previous = r.zoom;
        let anchor = r.pinch;
        r.set_zoom(factor, pinch);
        if previous == r.zoom {
            r.pinch = anchor;
            return;
        }
        if !r.quick {
            self.session.update(cx, |s, cx| {
                s.prefs.zoom = r.zoom;
                s.save_settings(cx);
            });
        }
        if pinch.is_some() {
            r.defer_detail(cx);
        } else {
            r.preview_settle = None;
        }
        cx.notify();
    }
}

#[cfg(test)]
mod tests {
    use super::{Document, current_book};
    use crate::protocol::Library;

    fn item() -> Document {
        Document {
            id: "n".into(),
            title: "Original".into(),
            kind: "notebook".into(),
            content_revision: 5,
            metadata_revision: 7,
            ..Default::default()
        }
    }

    fn library(item: Document) -> Library {
        Library {
            revision: 9,
            docs: [item].into(),
            ..Default::default()
        }
    }

    #[test]
    fn late_opens_retry_changed_members_once() {
        let before = item();
        for changed in [
            Document {
                content_revision: 9,
                ..item()
            },
            Document {
                title: "Renamed".into(),
                metadata_revision: 9,
                ..item()
            },
        ] {
            let catalog = library(changed.clone());
            assert_eq!(
                current_book(Some(&catalog), 8, &before, true).unwrap(),
                None
            );
            assert!(current_book(Some(&catalog), 8, &before, false).is_err());
            assert_eq!(
                current_book(Some(&catalog), 9, &changed, false).unwrap(),
                Some((9, changed))
            );
        }
    }

    #[test]
    fn late_opens_reject_removed_books_but_allow_intentional_trash_reads() {
        let removed = Library {
            revision: 9,
            ..Default::default()
        };
        let trash = Document {
            trash: true,
            ..item()
        };
        let catalog = library(trash.clone());
        let folder = library(Document {
            kind: "folder".into(),
            ..item()
        });
        for library in [None, Some(&removed), Some(&catalog), Some(&folder)] {
            assert!(current_book(library, 8, &item(), true).is_err());
        }
        assert_eq!(
            current_book(Some(&catalog), 9, &trash, true).unwrap(),
            Some((9, trash))
        );
    }

    #[test]
    fn unchanged_books_keep_the_latest_projection() {
        let projected = Document {
            title: "Pending".into(),
            pending: true,
            ..item()
        };
        let catalog = library(projected.clone());
        assert_eq!(
            current_book(Some(&catalog), 8, &item(), true).unwrap(),
            Some((9, projected))
        );
    }

    #[test]
    fn newer_open_can_lead_the_catalog() {
        let catalog = library(item());
        let newer = Document {
            content_revision: 10,
            ..item()
        };
        assert_eq!(
            current_book(Some(&catalog), 10, &newer, true).unwrap(),
            Some((10, newer))
        );
    }
}
