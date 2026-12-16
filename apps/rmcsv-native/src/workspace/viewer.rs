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

pub(super) async fn read_book(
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

impl Workspace {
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
        let state = self.session.read(cx);
        let Some(client) = state.client.clone() else {
            return;
        };
        let open = state.shared_book(&id);
        let reconnecting = self.session.update(cx, |s, cx| s.reconnecting(cx));
        self.task(
            "Opening…",
            async move {
                if let Some(open) = open {
                    return Ok(open);
                }
                read_book(client, id, None, reconnecting).await
            },
            move |s, (revision, mut item, book), cx| {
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
                if let Some(current) = s.session.read(cx).library().and_then(|lib| lib.find(&id)) {
                    item.title.clone_from(&current.title);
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
        if self.worker.is_some() && self.reader.is_none() && !self.editing {
            self.library.opening_ticket = Some(self.work_id);
        }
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
