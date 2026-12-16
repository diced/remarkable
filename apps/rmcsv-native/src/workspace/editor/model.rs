use crate::documents::{Document as Book, OutputPage, Paper};
use anyhow::{Context as _, Result, bail, ensure};
use gpui::Modifiers;
use std::{
    collections::{BTreeSet, HashSet},
    sync::Arc,
};

pub(super) const MAX_PAGES: usize = 20_000;
pub(super) const PAGE_LIMIT: &str = "A PDF can have at most 20,000 pages.";

pub(super) fn check_page_count(total: usize) -> Result<()> {
    ensure!(total <= MAX_PAGES, PAGE_LIMIT);
    Ok(())
}

pub(super) type Margins = [f64; 4];

pub(super) struct Source {
    pub(super) origin: Option<(String, u64)>,
    pub(super) name: String,
    pub(super) doc: Arc<Book>,
}

#[derive(Clone)]
pub(super) struct Sheet {
    pub(super) source: Arc<Source>,
    pub(super) page: usize,
    pub(super) bounds: Margins,
    pub(super) margins: Margins,
    pub(super) half: Option<&'static str>,
    pub(super) paper: Option<Paper>,
}

// Adjacent pages usually share a source. Visit each run once, including
// repeated sources after interleaving or reordering.
pub(super) fn source_runs(pages: &[Sheet]) -> impl Iterator<Item = &Arc<Source>> {
    pages
        .chunk_by(|a, b| Arc::ptr_eq(&a.source, &b.source))
        .map(|run| &run[0].source)
}

impl Sheet {
    pub(super) fn new(source: &Arc<Source>, page: usize) -> Self {
        Self {
            source: source.clone(),
            page,
            bounds: [0.; 4],
            margins: [0.; 4],
            half: None,
            paper: None,
        }
    }

    // Crop percentages on a split page are relative to that half. Resetting
    // the margins cannot accidentally reveal the other half.
    pub(super) fn crop(&self) -> Margins {
        let [l, t, r, b] = self.bounds;
        let w = 1. - (l + r) / 100.;
        let h = 1. - (t + b) / 100.;
        let [left, top, right, bottom] = self.margins;
        [l + w * left, t + h * top, r + w * right, b + h * bottom]
    }

    pub(super) fn output(&self) -> OutputPage<'_> {
        OutputPage {
            doc: &self.source.doc,
            index: self.page,
            crop: self.crop(),
            note: self.paper,
        }
    }

    pub(super) fn label(&self, index: usize) -> String {
        match self.paper {
            Some(Paper::Lined) => "Lined note".into(),
            Some(Paper::Blank) => "Blank note".into(),
            None if self.page == index && self.half.is_none() => self.source.name.clone(),
            None => format!(
                "p. {}{} · {}",
                self.page + 1,
                self.half.unwrap_or(""),
                self.source.name
            ),
        }
    }
}

#[derive(Default, Clone)]
pub(super) struct Draft {
    pub(super) version: u64,
    pub(super) pages: Vec<Sheet>,
    pub(super) selected: BTreeSet<usize>,
    pub(super) anchor: Option<usize>,
    pub(super) cursor: Option<usize>,
}

impl Draft {
    pub(super) fn annotated(&self, before: bool, after: bool) -> BTreeSet<usize> {
        let mut selected = BTreeSet::new();
        for (i, sheet) in self.pages.iter().enumerate() {
            if sheet.paper.is_none() && sheet.source.doc.pages[sheet.page].annotated {
                let first = i.saturating_sub(usize::from(before));
                let end = (i + 1 + usize::from(after)).min(self.pages.len());
                selected.extend(first..end);
            }
        }
        selected
    }

    pub(super) fn pick(&mut self, index: usize, modifiers: Modifiers) {
        if index >= self.pages.len() {
            return;
        }
        self.cursor = Some(index);
        let anchor = *self.anchor.get_or_insert(index);
        if modifiers.secondary() && !modifiers.shift {
            if !self.selected.insert(index) {
                self.selected.remove(&index);
            }
        } else {
            if !modifiers.secondary() {
                self.selected.clear();
            }
            if modifiers.shift {
                self.selected.extend(anchor.min(index)..=anchor.max(index));
                return;
            }
            self.selected.insert(index);
        }
        self.anchor = Some(index);
    }

    pub(super) fn select_range(&mut self, start: usize, count: usize) {
        self.selected = (start..start + count).collect();
        self.anchor = self.selected.first().copied();
        self.cursor = self.anchor;
    }

    // Imports and duplicates share the immutable source files. Build the new
    // order in a single allocation and leave the original draft intact for Undo.
    pub(super) fn with_inserted(
        &self,
        at: usize,
        sheets: impl ExactSizeIterator<Item = Sheet>,
    ) -> Result<Self> {
        let count = sheets.len();
        let total = self.pages.len() + count;
        check_page_count(total)?;
        let mut pages = Vec::with_capacity(total);
        pages.extend_from_slice(&self.pages[..at]);
        pages.extend(sheets);
        pages.extend_from_slice(&self.pages[at..]);
        Ok(Self::with_selection(pages, at, count))
    }

    fn with_selection(pages: Vec<Sheet>, at: usize, count: usize) -> Self {
        let mut next = Self {
            pages,
            ..Self::default()
        };
        next.select_range(at, count);
        next
    }

    pub(super) fn duplicate_selection(&self) -> Result<Self> {
        let &last = self.selected.last().context("Select pages to duplicate.")?;
        let copies = self.selected.iter().map(|&i| self.pages[i].clone());
        self.with_inserted(last + 1, copies)
    }

    pub(super) fn reverse_selection(&mut self) {
        // Only swap the selected slots. Unselected pages stay in place.
        let mut slots = self.selected.iter();
        while let (Some(&left), Some(&right)) = (slots.next(), slots.next_back()) {
            self.pages.swap(left, right);
        }
        // Toggling a page off can leave the cursor on a skipped slot.
        if self.cursor.is_none_or(|i| !self.selected.contains(&i)) {
            self.cursor = self.selected.first().copied();
            self.anchor = self.cursor;
        }
    }

    pub(super) fn retained(&self, keep: bool) -> Self {
        let cursor = self.cursor.unwrap_or_default();
        let earlier = self.selected.range(..cursor).count();
        if keep {
            let pages = self
                .selected
                .iter()
                .map(|&i| self.pages[i].clone())
                .collect();
            let mut next = Self::with_selection(pages, 0, self.selected.len());
            // Shift should extend from the page still in view, even when
            // Keep only discarded the old anchor.
            next.cursor = self
                .selected
                .len()
                .checked_sub(1)
                .map(|last| earlier.min(last));
            next.anchor = next.cursor;
            return next;
        }

        let mut picked = self.selected.iter().copied().peekable();
        let mut pages = Vec::with_capacity(self.pages.len() - self.selected.len());
        for (index, page) in self.pages.iter().enumerate() {
            if picked.next_if_eq(&index).is_none() {
                pages.push(page.clone());
            }
        }
        // Focus the next surviving sheet, or the preceding one at the end.
        let at = (cursor - earlier).min(pages.len().saturating_sub(1));
        let count = usize::from(!pages.is_empty());
        Self::with_selection(pages, at, count)
    }

    // Both drag and numeric moves use positions in the remaining pages.
    pub(super) fn with_moved(&self, selection: &BTreeSet<usize>, at: usize) -> Result<Self> {
        let remaining = self.pages.len() - selection.len();
        ensure!(
            at <= remaining,
            "Choose a position from 1 to {}.",
            remaining + 1
        );
        let mut indices = selection.iter().copied().peekable();
        let mut rest = self
            .pages
            .iter()
            .enumerate()
            .filter_map(|(i, page)| indices.next_if_eq(&i).is_none().then_some(page))
            .cloned();
        let mut pages = Vec::with_capacity(self.pages.len());
        pages.extend(rest.by_ref().take(at));
        pages.extend(selection.iter().map(|&i| self.pages[i].clone()));
        pages.extend(rest);
        Ok(Self::with_selection(pages, at, selection.len()))
    }

    pub(super) fn expanded(&self, paper: Option<Paper>) -> Result<Self> {
        let extra = self
            .selected
            .iter()
            .filter(|&&i| {
                let page = &self.pages[i];
                paper.is_some() || (page.paper.is_none() && page.half.is_none())
            })
            .count();
        if extra == 0 {
            bail!("Select an unsplit page first.");
        }
        check_page_count(self.pages.len() + extra)?;
        let mut next = Vec::with_capacity(self.pages.len() + extra);
        let mut selection = BTreeSet::new();
        let mut indices = self.selected.iter().copied().peekable();
        for (i, mut sheet) in self.pages.iter().cloned().enumerate() {
            if indices.next_if_eq(&i).is_some() {
                selection.insert(next.len());
                if paper.is_some() {
                    next.push(sheet.clone());
                    sheet.paper = paper;
                } else if sheet.paper.is_none() && sheet.half.is_none() {
                    let [l, t, r, b] = sheet.crop();
                    let middle = (100. + l - r) / 2.;
                    sheet.margins = [0.; 4];
                    sheet.bounds = [l, t, 100. - middle, b];
                    sheet.half = Some("L");
                    next.push(sheet.clone());
                    sheet.bounds = [middle, t, r, b];
                    sheet.half = Some("R");
                    selection.insert(next.len());
                }
            }
            next.push(sheet);
        }
        let anchor = selection.first().copied();
        Ok(Self {
            pages: next,
            selected: selection,
            anchor,
            cursor: anchor,
            ..Self::default()
        })
    }

    pub(super) fn sources(&self) -> Vec<Arc<Source>> {
        let mut seen = HashSet::new();
        source_runs(&self.pages)
            .filter(|source| seen.insert(Arc::as_ptr(&source.doc)))
            .cloned()
            .collect()
    }

    pub(super) fn interleaved(&self, front: &Source, back: &Source, reverse: bool) -> Result<Self> {
        ensure!(
            !Arc::ptr_eq(&front.doc, &back.doc),
            "Choose two different sources."
        );
        let is_front = |p: &Sheet| Arc::ptr_eq(&p.source.doc, &front.doc);
        let is_back = |p: &Sheet| Arc::ptr_eq(&p.source.doc, &back.doc);
        let first = self
            .pages
            .iter()
            .position(is_front)
            .context("Choose a front source.")?;
        let second = self
            .pages
            .iter()
            .position(is_back)
            .context("Choose a back source.")?;
        let at = first.min(second);
        let (prefix, rest) = self.pages.split_at(at);
        let mut pages = Vec::with_capacity(self.pages.len());
        pages.extend_from_slice(prefix);

        // Read both scans directly from the draft, preserving any unpaired tail.
        let mut fronts = rest.iter().filter(|p| is_front(p));
        let mut backs = rest.iter().filter(|p| is_back(p));
        loop {
            let a = fronts.next();
            let b = if reverse {
                backs.next_back()
            } else {
                backs.next()
            };
            if a.is_none() && b.is_none() {
                break;
            }
            pages.extend(a.cloned());
            pages.extend(b.cloned());
        }
        let count = pages.len() - at;
        pages.extend(rest.iter().filter(|p| !is_front(p) && !is_back(p)).cloned());
        Ok(Self::with_selection(pages, at, count))
    }
}
