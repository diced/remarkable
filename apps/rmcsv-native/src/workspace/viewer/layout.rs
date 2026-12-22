use super::*;

pub(super) const SIDE: f32 = 14.;
pub(super) const GAP: f32 = 7.;

#[derive(Default, Clone, Copy, PartialEq)]
pub(super) struct Layout {
    width: f32,
    height: f32,
    pub(super) content_width: f32,
    zoom: f32,
}

impl Layout {
    fn new(viewport: Size<Pixels>, sidebar: f32, widest: f32, zoom: f32) -> Self {
        let width = (f32::from(viewport.width) - sidebar - 2. * SIDE).max(80.);
        let height = (f32::from(viewport.height) - 40. - 2. * GAP).max(80.);
        let content_width = if zoom < 0. {
            width * (-zoom).max(1.)
        } else {
            width.max(width.min(height * widest) * zoom)
        };
        Self {
            width,
            height,
            content_width,
            zoom,
        }
    }

    pub(super) fn page_size(self, page: &crate::documents::Page) -> (f32, f32) {
        let aspect = (page.width / page.height) as f32;
        let fit = self.width.min(self.height * aspect);
        let width = if self.zoom < 0. {
            self.width * -self.zoom
        } else if self.zoom == 0. {
            fit
        } else {
            fit * self.zoom
        };
        (width, width / aspect)
    }

    pub(super) fn center(self) -> f32 {
        (self.width - self.content_width) / 2.
    }

    // All pages share one scroll area sized to the widest sheet. After a
    // turn, keep the same horizontal position where the new paper allows.
    pub(super) fn horizontal_offset(
        self,
        page: &crate::documents::Page,
        requested: f32,
    ) -> Point<Pixels> {
        let center = self.center();
        let pan = (self.page_size(page).0 - self.width).max(0.) / 2.;
        point(px(requested.clamp(center - pan, center + pan)), px(0.))
    }

    fn row_height(self, page: &crate::documents::Page) -> f32 {
        self.page_size(page).1 + 2. * GAP
    }

    // Convert the vertical position in the viewport to a sheet and an offset
    // inside that sheet. Adjacent sheets can have completely different heights.
    fn locate(self, doc: &Book, top: ListOffset, y: f32) -> (usize, f32) {
        let mut index = top.item_ix.min(doc.pages.len() - 1);
        let mut offset = f32::from(top.offset_in_item) + y;
        while index > 0 && offset < 0. {
            index -= 1;
            offset += self.row_height(&doc.pages[index]);
        }
        while index + 1 < doc.pages.len() {
            let height = self.row_height(&doc.pages[index]);
            if offset < height {
                break;
            }
            offset -= height;
            index += 1;
        }
        (index, offset)
    }

    fn scroll_top(self, doc: &Book, top: ListOffset, delta: f32) -> ListOffset {
        let (index, offset) = self.locate(doc, top, delta);
        let mut next = ListOffset {
            item_ix: index,
            offset_in_item: px(offset.max(0.)),
        };
        let height = self.height + 2. * GAP;
        let (bottom, end) = self.locate(doc, next, height);
        if bottom + 1 == doc.pages.len() {
            let remaining = self.row_height(&doc.pages[bottom]) - end;
            if remaining < 0. {
                let (index, offset) = self.locate(doc, next, remaining);
                next = ListOffset {
                    item_ix: index,
                    offset_in_item: px(offset.max(0.)),
                };
            }
        }
        next
    }
}

impl Reader {
    // Reload the page in this window, even if another window has since
    // recorded a different page or the tablet inserted sheets before it.
    pub(super) fn restore_view(&mut self, previous: &Self) {
        let Some(old) = previous.doc.pages.get(previous.page) else {
            return;
        };
        let Some(last) = self.doc.pages.len().checked_sub(1) else {
            return;
        };
        self.zoom = previous.zoom;
        self.rail = previous.rail;
        let found = self.doc.pages.iter().position(|page| page.id == old.id);
        self.page = found.unwrap_or(previous.page.min(last));
        self.thumbs.reveal(self.page, ScrollStrategy::Center);

        self.initial_offset = if found.is_some() {
            previous.page_offset()
        } else {
            [0.; 2]
        };
    }

    // Page widths keep the same line in view as a sheet grows, or when the
    // viewport changes between a jump, a reload and reopening the notebook.
    pub(super) fn page_offset(&self) -> [f32; 2] {
        if self.layout.height == 0. {
            return self.initial_offset;
        }
        let top = self.pages.logical_scroll_top();
        let (width, height) = self.layout.page_size(&self.doc.pages[self.page]);
        let width = width.max(1.);
        let x = f32::from(self.horizontal.offset().x) - self.layout.center();
        let y = if top.item_ix == self.page && height > self.layout.height + 0.5 {
            f32::from(top.offset_in_item)
        } else {
            0.
        };
        [x / width, y / width]
    }

    pub(super) fn restore_offset(&self, [x, y]: [f32; 2]) {
        let page = &self.doc.pages[self.page];
        let (width, height) = self.layout.page_size(page);
        self.horizontal.set_offset(
            self.layout
                .horizontal_offset(page, self.layout.center() + x * width),
        );
        self.pages.scroll_to(ListOffset {
            item_ix: self.page,
            offset_in_item: px((y * width).clamp(0., (height - self.layout.height).max(0.))),
        });
    }

    // An unmeasured GPUI list row has zero height. After a long page
    // jump a flick could skip every unseen sheet. We already know their
    // dimensions, so resolve the delta without creating views for them.
    pub(super) fn scroll(&mut self, delta: Point<Pixels>) {
        let layout = self.layout;
        if delta.x.abs() > delta.y.abs() {
            let previous = self.horizontal.offset();
            let x = f32::from(previous.x + delta.x);
            let next = layout.horizontal_offset(&self.doc.pages[self.page], x);
            if next != previous {
                self.cancel_match_jump();
                self.horizontal.set_offset(next);
            }
            return;
        }
        let top = self.pages.logical_scroll_top();
        let next = layout.scroll_top(&self.doc, top, -f32::from(delta.y));
        // At low zoom several pages fit onscreen. A wheel event at the
        // boundary must not replace the selected sheet with the middle one.
        if next.item_ix == top.item_ix
            && (next.offset_in_item - top.offset_in_item).abs() < px(0.001)
        {
            return;
        }
        self.cancel_match_jump();
        self.pages.scroll_to(next);
        self.scrolled();
    }

    pub(super) fn page_step(&mut self, forward: bool) {
        let top = self.pages.logical_scroll_top();
        let page = self.page;
        let last = self.doc.pages.len() - 1;
        let offset = if top.item_ix == page {
            f32::from(top.offset_in_item)
        } else {
            0.
        };
        let height = self.layout.height;
        let bottom = |i| (self.layout.page_size(&self.doc.pages[i]).1 - height).max(0.);
        // Keep a little context between screens on continuous notebook pages.
        // At a sheet boundary land on the adjacent edge, in either direction.
        let step = height * 0.9;
        let (target, y) = if forward && offset + 0.5 < bottom(page) {
            (page, (offset + step).min(bottom(page)))
        } else if !forward && offset > 0.5 {
            (page, (offset - step).max(0.))
        } else if forward && page < last {
            (page + 1, 0.)
        } else if !forward && page > 0 {
            (page - 1, bottom(page - 1))
        } else {
            return;
        };
        self.set_page(target);
        self.pages.scroll_to(ListOffset {
            item_ix: target,
            offset_in_item: px(y),
        });
    }

    fn scrolled(&mut self) {
        if self.doc.pages.is_empty() || self.layout.height == 0. {
            return;
        }
        let top = self.pages.logical_scroll_top();
        let (index, _) = self
            .layout
            .locate(&self.doc, top, self.layout.height / 2. + GAP);
        if self.page != index {
            self.select_page(index);
        }
    }

    pub(super) fn set_page(&mut self, index: usize) {
        self.cancel_match_jump();
        self.select_page(index);
    }

    // Resize can change the page at the viewport center without a user turn.
    fn select_page(&mut self, index: usize) {
        if index != self.page {
            self.initial_offset = [0.; 2];
            self.quick_match = None;
            self.pending_match = None;
        }
        self.page = index;
        self.thumbs.reveal(index, ScrollStrategy::Nearest);
        let x = f32::from(self.horizontal.offset().x);
        self.horizontal
            .set_offset(self.layout.horizontal_offset(&self.doc.pages[index], x));
    }

    pub(super) fn set_zoom(&mut self, factor: f32, pinch: Option<Point<Pixels>>) {
        if self.doc.pages.is_empty() {
            return;
        }
        // On a continuous notebook, fitting the width can already be far
        // beyond 6× fit-page. Keep adjusting in the user's chosen mode.
        self.zoom = if factor <= 0. {
            factor
        } else if self.zoom < 0. {
            (self.zoom * factor).clamp(-6., -0.25)
        } else {
            let current = if self.zoom == 0. { 1. } else { self.zoom };
            (current * factor).clamp(0.25, 6.)
        };
        self.pinch = pinch;
    }

    pub(super) fn reveal_match(&mut self) {
        if let Some(anchor) = self.pending_match.take()
            && let Some(page) = self.doc.pages.get(self.page)
        {
            let (width, height) = self.layout.page_size(page);
            let left = self.layout.center() + (0.5 - anchor.x) * width;
            self.horizontal
                .set_offset(self.layout.horizontal_offset(page, left));
            let viewport = self.layout.height;
            let offset =
                (height * anchor.y - viewport * 0.5).clamp(0., (height - viewport).max(0.));
            self.pages.scroll_to(ListOffset {
                item_ix: self.page,
                offset_in_item: px(offset),
            });
        }
    }

    pub(super) fn resize(&mut self, viewport: Size<Pixels>, sidebar: f32) {
        let mut next = Layout::new(viewport, sidebar, self.widest, self.zoom);
        // Whole-page fit can shrink several screens of writing to a sliver.
        // Fit this reader to width without changing the saved zoom preference.
        if self.pending_match.is_some()
            && self.zoom == 0.
            && let Some(page) = self.doc.pages.get(self.page)
            && page.height > 2. * page.width
            && next.page_size(page).0 < next.width * 0.6
        {
            self.zoom = -1.;
            next = Layout::new(viewport, sidebar, self.widest, self.zoom);
        }
        let old = self.layout;
        let pinch = self.pinch.take();
        if next == old {
            return;
        }
        self.layout = next;
        if self.doc.pages.is_empty() {
            return;
        }
        // Going from a whole-sheet overview to Width should start at
        // the top, even when the page is dozens of screens tall.
        let from_fit = old.zoom == 0. && self.zoom == -1. && pinch.is_none();
        if old.height == 0. || self.zoom == 0. || from_fit || self.pending_match.is_some() {
            let offset = if old.height == 0. && self.pending_match.is_none() {
                self.initial_offset
            } else {
                [0.; 2]
            };
            self.restore_offset(offset);
        } else {
            // Keep the paper under the pinch center stationary. Keyboard zoom
            // and window resizing use the center of the reading area instead.
            let bounds = self.horizontal.bounds();
            let (x, y) = pinch.map_or((old.width / 2., old.height / 2.), |p| {
                (
                    f32::from(p.x - bounds.left()) - SIDE,
                    f32::from(p.y - bounds.top()) - GAP,
                )
            });
            let (index, offset) = old.locate(&self.doc, self.pages.logical_scroll_top(), y + GAP);
            let page = &self.doc.pages[index];
            let (w, h) = old.page_size(page);
            let (new_w, new_h) = next.page_size(page);
            let dx = x - f32::from(self.horizontal.offset().x) - old.content_width / 2.;
            let left = x * next.width / old.width - next.content_width / 2. - dx * new_w / w;
            self.horizontal
                .set_offset(next.horizontal_offset(page, left));
            let top = (offset - GAP) * new_h / h - y * next.height / old.height;
            let anchor = ListOffset {
                item_ix: index,
                offset_in_item: px(0.),
            };
            self.pages
                .scroll_to(next.scroll_top(&self.doc, anchor, top));
            // Programmatic list scrolling does not run the wheel handler.
            // A pinch over an adjacent sheet can make it the current page.
            self.scrolled();
        }
        // GPUI handles list-width changes. In Width mode a height-only
        // resize moves the viewport but every page keeps its measurements.
        let width_only = old.zoom < 0. && old.zoom == next.zoom && old.width == next.width;
        if old.height > 0. && old.content_width == next.content_width && !width_only {
            self.pages.remeasure_items(0..self.doc.pages.len());
        }
    }
}

#[cfg(test)]
mod tests {
    use super::{Book, Document, Reader};
    use gpui::{point, px, size};
    use std::{collections::BTreeMap, sync::Arc};

    #[test]
    fn manual_navigation_supersedes_a_match_but_passive_layout_preserves_it() {
        let book = Book::open(
            "n",
            BTreeMap::from([("n.content".into(), br#"{"pageCount":3}"#.to_vec())]),
        )
        .unwrap();
        let mut reader = Reader::new(
            Arc::new(book),
            Document::default(),
            false,
            &Default::default(),
        );
        reader.set_zoom(-2., None);
        let anchor = Some(point(0.5, 0.8));
        reader.pending_match = anchor;
        reader.resize(size(px(900.), px(700.)), 0.);
        reader.resize(size(px(850.), px(700.)), 0.);
        reader.scroll(point(px(0.), px(48.)));
        assert_eq!(reader.pending_match, anchor);
        reader.reveal_match();
        assert!(reader.pages.logical_scroll_top().offset_in_item > px(0.));

        reader.pending_match = anchor;
        reader.scroll(point(px(0.), px(48.)));
        assert_eq!(reader.page, 0);
        assert!(reader.pending_match.is_none());

        reader.pending_match = anchor;
        reader.scroll(point(px(48.), px(0.)));
        assert!(reader.pending_match.is_none());

        reader.pending_match = anchor;
        reader.set_page(1);
        assert!(reader.pending_match.is_none());
    }
}
