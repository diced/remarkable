//! Per-window page images, resolutions and in-flight render slots.
mod jobs;
mod region;
mod view;

use super::*;
use region::Region;
use std::{collections::VecDeque, sync::Weak};
use tokio_util::sync::CancellationToken;

#[derive(Clone, Copy, Eq, PartialEq, Hash)]
enum Raster {
    Whole(u32),
    Detail(Region),
}

impl Raster {
    fn is_thumbnail(self) -> bool {
        matches!(self, Self::Whole(0..400))
    }
}

const MAX_PREVIEW_BYTES: usize = 192 << 20;
const IDLE_PREVIEW_BYTES: usize = 48 << 20;
type Key = (usize, usize, Raster);
type Detail = (Region, Arc<RenderImage>);

struct Cached {
    document: Weak<Book>,
    image: Result<Arc<RenderImage>, String>,
    warning: Option<Arc<str>>,
    seen: u64,
    size: usize,
}

struct Pending {
    stop: CancellationToken,
    seen: u64,
}

#[derive(Default)]
pub(in crate::workspace) struct RenderCache {
    frames: HashMap<Key, Cached>,
    variants: HashMap<(usize, usize), Vec<Raster>>,
    grid_slots: usize,
    vectors: Arc<crate::documents::PreviewCache>,
    busy: HashMap<Key, Pending>,
    waiting: VecDeque<(Key, Weak<Book>)>,
    repaint: Option<Task<()>>,
    bytes: usize,
    stamp: u64,
    frame_start: u64,
    pub(super) hidden: bool,
    trim_timer: Option<Task<()>>,
    idle_trim: Option<Debounce>,
}
impl RenderCache {
    pub(in crate::workspace) fn vectors(&self) -> Arc<crate::documents::PreviewCache> {
        self.vectors.clone()
    }

    pub(in crate::workspace) fn warning(&self, doc: &Arc<Book>, index: usize) -> Option<Arc<str>> {
        let id = Arc::as_ptr(doc) as usize;
        self.variants
            .get(&(id, index))?
            .iter()
            .find_map(|&kind| self.frames.get(&(id, index, kind))?.warning.clone())
    }

    pub(in crate::workspace) fn begin_frame(&mut self, cx: &mut Cx) {
        self.frame_start = self.stamp;
        self.grid_slots = 0;
        // Rebuild the queue from this frame's visible rows. Any draw also
        // presents results from the previous batch.
        self.waiting.clear();
        self.repaint = None;
        if !self.busy.is_empty() {
            // Virtual lists and detail canvases request pixels during layout
            // and prepaint. Wait for both before retiring work from the last frame.
            let owner = cx.weak_entity();
            cx.defer(move |cx| {
                let _ = owner.read_with(cx, |workspace, _| {
                    workspace.previews.cancel_unseen();
                });
            });
        }
    }

    fn cancel_unseen(&self) {
        for job in self.busy.values() {
            if job.seen <= self.frame_start {
                job.stop.cancel();
            }
        }
    }

    fn stop_pending(&mut self) {
        self.waiting.clear();
        self.repaint = None;
        // Retired workers still count against the limit until they return.
        for job in self.busy.values() {
            job.stop.cancel();
        }
    }

    pub(in crate::workspace) fn visibility_changed(&mut self, visible: bool, cx: &mut Cx) {
        self.hidden = !visible;
        self.trim_timer = None;
        self.idle_trim = None;
        if visible {
            cx.notify();
        } else {
            self.stop_pending();
            self.vectors.clear();
            // Keep the last displayed pixels for an immediate return. Discard
            // previous zoom levels, offscreen thumbnails and old regions.
            self.prune(cx);
            // A single zoomed region can add tens of MiB per window. Keep
            // the page overview so the reader paints immediately on return.
            if self
                .frames
                .keys()
                .any(|key| matches!(key.2, Raster::Detail(_)))
            {
                self.trim_timer = Some(cx.spawn(async |owner, cx| {
                    cx.background_executor()
                        .timer(std::time::Duration::from_secs(30))
                        .await;
                    let _ = owner.update(cx, |s, cx| {
                        if s.previews.hidden {
                            s.previews.evict(cx, |key, entry| {
                                matches!(key.2, Raster::Detail(_)) && entry.image.is_ok()
                            });
                        }
                    });
                }));
            }
        }
    }

    fn keep_pending(&mut self, key: Key) -> bool {
        let Some(job) = self.busy.get_mut(&key) else {
            return false;
        };
        job.seen = self.stamp;
        true
    }

    fn needs_upgrade(&mut self, key: Key, fallback: u32, limit: u32, settling: bool) -> bool {
        let sufficient = matches!(key.2, Raster::Whole(width)
            if fallback >= width && fallback <= limit.min(width * 3 / 2));
        // A flick defers new work. Mark an identical job as visible before
        // returning the thumbnail, so it can finish without restarting.
        !sufficient && !self.keep_pending(key) && !settling
    }

    fn pending_detail(&mut self, doc: usize, index: usize, region: Region) -> bool {
        // Just one detail per page can run. At a page edge the visible
        // region can shrink while the original job still covers it all.
        for (&(id, page, kind), job) in &mut self.busy {
            if id == doc
                && page == index
                && let Raster::Detail(part) = kind
            {
                if region.overlap(part) == region.area() {
                    job.seen = self.stamp;
                }
                return true;
            }
        }
        false
    }

    // A fractional scroll can expose one extra row.
    // Otherwise a large window continuously evicts its own visible thumbnails.
    pub(in crate::workspace) fn fit_grid(&mut self, columns: usize, rows: f32, count: usize) {
        self.grid_slots = ((rows.ceil() as usize + 1) * columns).min(count);
    }

    fn remove(&mut self, key: Key) -> Option<Arc<RenderImage>> {
        let entry = self.frames.remove(&key)?;
        self.bytes -= entry.size;
        let page = (key.0, key.1);
        if let Some(variants) = self.variants.get_mut(&page) {
            variants.retain(|&kind| kind != key.2);
            if variants.is_empty() {
                self.variants.remove(&page);
            }
        }
        entry.image.ok()
    }

    fn retry(&mut self, doc: usize, index: usize) {
        let Some(variants) = self.variants.get(&(doc, index)).cloned() else {
            return;
        };
        for kind in variants {
            let key = (doc, index, kind);
            if self
                .frames
                .get(&key)
                .is_some_and(|entry| entry.image.is_err())
            {
                self.remove(key);
            }
        }
    }

    pub(in crate::workspace) fn prune(&mut self, cx: &mut App) {
        let hidden = self.hidden;
        let start = self.frame_start;
        self.evict(cx, |_, e| {
            e.document.strong_count() == 0 || (hidden && e.seen <= start)
        });
    }

    fn evict(&mut self, cx: &mut App, discard: impl Fn(&Key, &Cached) -> bool) {
        let stale: Vec<_> = self
            .frames
            .iter()
            .filter_map(|(key, entry)| discard(key, entry).then_some(*key))
            .collect();
        if !stale.is_empty() {
            let frames: Vec<_> = stale
                .into_iter()
                .filter_map(|key| self.remove(key))
                .collect();
            cx.defer(move |cx| {
                for frame in frames {
                    cx.drop_image(frame, None);
                }
            });
        }
    }

    pub(in crate::workspace) fn clear(&mut self, cx: &mut App) {
        self.trim_timer = None;
        self.idle_trim = None;
        self.stop_pending();
        self.variants.clear();
        self.vectors = Arc::default();
        // During a click handler the active window is borrowed out of App.
        // Release its atlas entries once GPUI returns it.
        if self.frames.is_empty() {
            return;
        }
        let frames = std::mem::take(&mut self.frames);
        cx.defer(move |cx| {
            for entry in frames.into_values() {
                if let Ok(frame) = entry.image {
                    cx.drop_image(frame, None);
                }
            }
        });
        self.bytes = 0;
    }

    // Paint any overlap while a sharper region loads. A previously rendered
    // rectangle that covers the full request needs no replacement.
    fn detail(&mut self, doc: usize, index: usize, region: Region) -> (Option<Detail>, bool) {
        let key = (doc, index, Raster::Detail(region));
        self.stamp += 1;
        let pending = match self.frames.get_mut(&key) {
            Some(entry) => {
                entry.seen = self.stamp;
                if let Ok(image) = &entry.image {
                    return (Some((region, image.clone())), false);
                }
                // Retain an overlapping section until an explicit retry.
                true
            }
            None => self.pending_detail(doc, index, region),
        };
        let best = self
            .variants
            .get(&(doc, index))
            .into_iter()
            .flatten()
            .filter_map(|&kind| {
                let Raster::Detail(part) = kind else {
                    return None;
                };
                let area = region.overlap(part);
                let entry = self.frames.get(&(doc, index, kind))?;
                (area > 0 && entry.image.is_ok()).then_some((area, entry.seen, part))
            })
            .max_by_key(|&(area, seen, _)| (area, seen));
        let Some((area, _, part)) = best else {
            return (None, !pending);
        };
        let entry = self
            .frames
            .get_mut(&(doc, index, Raster::Detail(part)))
            .unwrap();
        entry.seen = self.stamp;
        let covered = area == region.area();
        let image = entry.image.as_ref().ok().map(|img| (part, img.clone()));
        (image, !covered && !pending)
    }

    // Keep recent pages for a quick step back. Never evict an image used
    // by the current frame just because a large window exceeded the target.
    fn trim_idle(&mut self, cx: &mut App) {
        let mut excess = self.bytes.saturating_sub(IDLE_PREVIEW_BYTES);
        if excess == 0 {
            return;
        }
        let mut old: Vec<_> = self
            .frames
            .values()
            .filter(|entry| entry.seen <= self.frame_start && entry.size != 0)
            .map(|entry| (entry.seen, entry.size))
            .collect();
        old.sort_unstable();
        let mut cutoff = 0;
        for (seen, size) in old {
            cutoff = seen;
            excess = excess.saturating_sub(size);
            if excess == 0 {
                break;
            }
        }
        self.evict(cx, |_, entry| entry.seen <= cutoff && entry.size != 0);
    }

    fn insert(&mut self, key: Key, entry: Cached, cx: &mut Cx) {
        while self.bytes + entry.size > MAX_PREVIEW_BYTES
            || self.frames.len() >= self.grid_slots.max(192)
        {
            let Some(old) = self
                .frames
                .iter()
                .min_by_key(|(_, e)| e.seen)
                .map(|(&k, _)| k)
            else {
                break;
            };
            if let Some(frame) = self.remove(old) {
                cx.drop_image(frame, None)
            }
        }
        self.bytes += entry.size;
        self.variants.entry((key.0, key.1)).or_default().push(key.2);
        self.frames.insert(key, entry);
        if self.bytes > IDLE_PREVIEW_BYTES {
            Debounce::schedule(&mut self.idle_trim, Duration::from_secs(60), cx, |s, cx| {
                s.previews.idle_trim = None;
                s.previews.trim_idle(cx);
            });
        }
    }
}

#[cfg(test)]
mod tests {
    use super::{Book, CancellationToken, Key, Pending, Raster, Region, RenderCache};
    use std::{collections::BTreeMap, sync::Arc};

    fn pending(cache: &mut RenderCache, key: Key) -> CancellationToken {
        let stop = CancellationToken::new();
        cache.busy.insert(
            key,
            Pending {
                stop: stop.clone(),
                seen: cache.stamp,
            },
        );
        cache.frame_start = cache.stamp;
        stop
    }

    #[test]
    fn a_flick_keeps_the_current_page_upgrade_but_defers_new_work() {
        let mut cache = RenderCache::default();
        let key = (1, 498, Raster::Whole(1536));
        let stop = pending(&mut cache, key);
        cache.stamp += 1;
        assert!(!cache.needs_upgrade(key, 192, u32::MAX, true));
        cache.cancel_unseen();
        assert!(!stop.is_cancelled());
        cache.frame_start = cache.stamp;
        cache.stamp += 1;
        let zoomed = (1, 498, Raster::Whole(1792));
        assert!(!cache.needs_upgrade(zoomed, 192, u32::MAX, true));
        cache.cancel_unseen();
        assert!(stop.is_cancelled());
        assert!(cache.needs_upgrade(zoomed, 192, u32::MAX, false));
        assert!(!cache.needs_upgrade(zoomed, 2048, u32::MAX, false));
    }

    #[test]
    fn a_pending_detail_survives_while_it_covers_the_visible_page() {
        let book = Arc::new(
            Book::open(
                "n",
                BTreeMap::from([("n.content".into(), br#"{"pageCount":500}"#.to_vec())]),
            )
            .unwrap(),
        );
        let doc = Arc::as_ptr(&book) as usize;
        let page = book.pages.len() - 2;
        let original = Region {
            full: [3072, 4096],
            rect: [0, 2048, 2048, 2048],
        };
        let smaller = Region {
            rect: [0, 2304, 2048, 1792],
            ..original
        };
        let shifted = Region {
            rect: [256, 2304, 2048, 1792],
            ..original
        };
        let zoomed = Region {
            full: [3840, 5120],
            ..smaller
        };
        for (next, keep) in [
            (original, true),
            (smaller, true),
            (shifted, false),
            (zoomed, false),
        ] {
            let mut cache = RenderCache::default();
            assert!(cache.detail(doc, page, original).1);
            let stop = pending(&mut cache, (doc, page, Raster::Detail(original)));
            assert!(!cache.detail(doc, page, next).1);
            cache.cancel_unseen();
            assert_eq!(!stop.is_cancelled(), keep);
        }
    }
}
