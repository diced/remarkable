use super::{Cx, Picker, Preset};
use std::{fmt::Write, sync::Arc};

#[derive(Clone, Copy, PartialEq, Eq)]
pub(super) enum RangeError {
    TooLong,
    Incomplete,
    Reversed,
    Outside,
    Syntax,
}

impl RangeError {
    pub(super) fn message(self, count: usize) -> String {
        match self {
            Self::TooLong => "Shorten the range or use All pages".into(),
            Self::Incomplete => "Finish the page range".into(),
            Self::Reversed => "Put the smaller page number first".into(),
            Self::Outside if count == 1 => "This document has one page".into(),
            Self::Outside => format!("Use page numbers from 1 to {count}"),
            Self::Syntax => "Use commas and dashes, like 1, 3-5".into(),
        }
    }
}

// Pairs of zero-based, half-open endpoints. A whole notebook takes one pair.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub(super) struct Selection {
    bounds: Arc<[usize]>,
    len: usize,
}

impl Selection {
    fn new(bounds: Vec<usize>) -> Self {
        let len = bounds.as_chunks::<2>().0.iter().map(|[a, b]| b - a).sum();
        Self {
            bounds: bounds.into(),
            len,
        }
    }

    pub(super) fn single(index: usize) -> Self {
        Self::new(vec![index, index + 1])
    }

    pub(super) fn all(count: usize) -> Self {
        if count == 0 {
            Self::default()
        } else {
            Self::new(vec![0, count])
        }
    }

    pub(super) fn parse(text: &str, count: usize) -> Result<Self, RangeError> {
        if text.len() > 120_000 {
            return Err(RangeError::TooLong);
        }
        let text = text.trim();
        if text.is_empty() {
            return Ok(Self::default());
        }
        if text.eq_ignore_ascii_case("all") {
            return Ok(Self::all(count));
        }
        let page = |s: &str| {
            let s = s.trim();
            if s.is_empty() {
                return Err(RangeError::Incomplete);
            }
            if !s.bytes().all(|b| b.is_ascii_digit()) {
                return Err(RangeError::Syntax);
            }
            s.parse::<usize>()
                .ok()
                .filter(|p| (1..=count).contains(p))
                .ok_or(RangeError::Outside)
        };
        let mut ranges = Vec::new();
        for part in text.split(',') {
            let (start, end) = match part.split_once(['-', '–', '—']) {
                Some((left, right)) => (page(left)?, page(right)?),
                None => {
                    let number = page(part)?;
                    (number, number)
                }
            };
            if start > end {
                return Err(RangeError::Reversed);
            }
            ranges.push((start - 1, end));
        }
        ranges.sort_unstable();
        Ok(Self::from_sorted(ranges))
    }

    // Bookmarks, annotations and Find all enumerate pages in reading order.
    pub(super) fn from_pages(indices: impl Iterator<Item = usize>) -> Self {
        Self::from_sorted(indices.map(|i| (i, i + 1)))
    }

    // Find may combine typed text and an imported handwriting record. Never
    // open a partial export or pass a stale position to the preview grid.
    pub(super) fn from_matches(indices: &[usize], count: usize) -> Option<Self> {
        indices
            .iter()
            .all(|&page| page < count)
            .then(|| Self::from_pages(indices.iter().copied()))
    }

    pub(super) fn with_neighbors(&self, count: usize, before: bool, after: bool) -> Self {
        if !before && !after {
            return self.clone();
        }
        Self::from_sorted(self.bounds.as_chunks::<2>().0.iter().map(|&[start, end]| {
            (
                start.saturating_sub(usize::from(before)),
                (end + usize::from(after)).min(count),
            )
        }))
    }

    fn from_sorted(ranges: impl IntoIterator<Item = (usize, usize)>) -> Self {
        let mut bounds: Vec<usize> = Vec::new();
        for (first, end) in ranges {
            if let Some(last) = bounds.last_mut()
                && first <= *last
            {
                *last = end.max(*last);
            } else {
                bounds.extend([first, end]);
            }
        }
        Self::new(bounds)
    }

    pub(super) fn contains(&self, index: usize) -> bool {
        self.bounds.partition_point(|&p| p <= index) % 2 == 1
    }

    pub(super) fn set_range(&mut self, index: usize, anchor: usize, select: bool) {
        let first = anchor.min(index);
        let end = anchor.max(index) + 1;
        let left = self.bounds.partition_point(|&p| p < first);
        let right = self.bounds.partition_point(|&p| p <= end);
        // Add a boundary only where the new state differs from its neighbor.
        let mut bounds = Vec::with_capacity(self.bounds.len() - (right - left) + 2);
        bounds.extend_from_slice(&self.bounds[..left]);
        if (left % 2 == 1) != select {
            bounds.push(first);
        }
        if (right % 2 == 1) != select {
            bounds.push(end);
        }
        bounds.extend_from_slice(&self.bounds[right..]);
        *self = Self::new(bounds);
    }

    pub(super) fn len(&self) -> usize {
        self.len
    }

    pub(super) fn first(&self) -> Option<usize> {
        self.bounds.first().copied()
    }

    pub(super) fn indices(&self) -> Vec<usize> {
        let mut indices = Vec::with_capacity(self.len);
        for &[start, end] in self.bounds.as_chunks::<2>().0 {
            indices.extend(start..end);
        }
        indices
    }

    pub(super) fn text(&self) -> String {
        let mut out = String::new();
        for &[start, end] in self.bounds.as_chunks::<2>().0 {
            if !out.is_empty() {
                out.push(',');
            }
            write!(out, "{}", start + 1).unwrap();
            if start + 1 < end {
                write!(out, "-{end}").unwrap();
            }
        }
        out
    }
}

#[test]
fn stale_search_results_cannot_reach_export_review() {
    assert!(Selection::from_matches(&[0, 1, 2], 2).is_none());
    assert!(Selection::from_matches(&[usize::MAX], 2).is_none());
    assert_eq!(
        Selection::from_matches(&[0, 1], 2).unwrap().indices(),
        [0, 1]
    );
}

fn page_at_caret(text: &str, caret: usize) -> Option<usize> {
    let (left, right) = text.split_at(caret);
    let start = left.trim_end_matches(|c: char| c.is_ascii_digit()).len();
    let end = text.len() - right.trim_start_matches(|c: char| c.is_ascii_digit()).len();
    text[start..end].parse::<usize>().ok()?.checked_sub(1)
}

impl Picker {
    pub(super) fn begin_selection(&mut self, preset: Preset) {
        // Resolve against the old subset before switching to all pages.
        self.cursor = self.keyboard_page();
        self.anchor = self.cursor;
        self.preset = preset;
        self.search_warning = None;
        self.keyboard = false;
        self.extension = None;
        self.reveal |= self.review.take().is_some();
    }
    pub(super) fn type_range(&mut self, text: &str, caret: usize) {
        self.checkpoint(true);
        self.saved = false;
        self.begin_selection(Preset::Custom);
        self.selection = Selection::parse(text, self.doc.pages.len());
        if let Ok(selected) = &self.selection
            && let Some(page) = selected.first()
        {
            self.cursor = page_at_caret(text, caret)
                .filter(|&n| selected.contains(n))
                .unwrap_or(page);
            self.anchor = self.cursor;
            self.reveal = true;
        }
    }
    pub(super) fn sync_range(&mut self, selection: Selection, cx: &mut Cx) {
        self.saved = false;
        self.range
            .update(cx, |field, cx| field.select_text(selection.text(), cx));
        self.selection = Ok(selection);
    }
    pub(super) fn apply(&mut self, preset: Preset, cx: &mut Cx) {
        if preset == self.preset
            && self.review.is_none()
            && (preset != Preset::Custom || self.selection.as_ref().is_ok_and(|s| s.len() == 0))
        {
            return;
        }
        self.checkpoint(false);
        self.apply_preset(preset, cx)
    }

    pub(super) fn toggle_neighbor(&mut self, before: bool, cx: &mut Cx) {
        self.checkpoint(false);
        if before {
            self.before = !self.before;
        } else {
            self.after = !self.after;
        }
        self.apply_preset(self.preset, cx)
    }

    fn apply_preset(&mut self, preset: Preset, cx: &mut Cx) {
        let selected = match preset {
            Preset::All => Selection::all(self.doc.pages.len()),
            Preset::Current => Selection::single(self.current),
            Preset::Annotated => Selection::from_pages(
                self.doc
                    .pages
                    .iter()
                    .enumerate()
                    .filter_map(|(i, p)| p.annotated.then_some(i)),
            ),
            Preset::Bookmarked => self.bookmarks.clone(),
            Preset::Custom => Selection::default(),
        };
        let selected = if preset.supports_neighbors() {
            selected.with_neighbors(self.doc.pages.len(), self.before, self.after)
        } else {
            selected
        };
        self.begin_selection(preset);
        if preset != Preset::All
            && let Some(first) = selected.first()
        {
            self.cursor = first;
            self.anchor = first;
            self.reveal = true;
        }
        self.sync_range(selected, cx);
    }
    pub(super) fn choose(&mut self, index: usize, extend: bool, keyboard: bool, cx: &mut Cx) {
        if index >= self.doc.pages.len() {
            return;
        }
        // Holding Shift extends one gesture, even when the range shrinks.
        if !extend || self.extension.is_none() {
            self.checkpoint(false);
        }
        self.preset = Preset::Custom;
        self.cursor = index;
        self.keyboard = keyboard;
        self.reveal |= keyboard || self.review.is_some();
        let mut selected = self.selection.clone().unwrap_or_default();
        let select = !selected.contains(index);
        if extend && self.review.is_none() {
            let (base, add) = self
                .extension
                .get_or_insert_with(|| (selected.clone(), select));
            selected = base.clone();
            selected.set_range(index, self.anchor, *add);
        } else {
            self.extension = None;
            if !extend {
                self.anchor = index;
            }
            selected.set_range(index, self.anchor, select);
        }
        if self.review.is_some() {
            let remaining = selected.indices();
            if !remaining.is_empty() {
                let next = remaining
                    .partition_point(|&n| n < index)
                    .min(remaining.len() - 1);
                self.cursor = remaining[next];
                self.anchor = self.cursor;
                self.review = Some(remaining.into());
            } else {
                self.review = None;
            }
        }
        self.sync_range(selected, cx);
    }
    pub(super) fn toggle_review(&mut self) {
        self.extension = None;
        self.cursor = self.keyboard_page();
        if self.review.take().is_none()
            && let Ok(selected) = &self.selection
            && let Some(first) = selected.first()
        {
            if !selected.contains(self.cursor) {
                self.cursor = first
            }
            self.review = Some(selected.indices().into());
        }
        self.anchor = self.cursor;
        self.reveal = true;
    }
}
