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
        let mut next = Self {
            pages,
            ..Self::default()
        };
        next.select_range(at, count);
        Ok(next)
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

    pub(super) fn retain_selection(&mut self, keep: bool) {
        let cursor = self.cursor.unwrap_or_default();
        let earlier = self.selected.range(..cursor).count();
        let mut picked = self.selected.iter().copied().peekable();
        let mut index = 0;
        self.pages.retain(|_| {
            let selected = picked.next_if_eq(&index).is_some();
            index += 1;
            selected == keep
        });

        if self.pages.is_empty() {
            self.select_range(0, 0);
        } else if keep {
            self.select_range(0, self.pages.len());
            self.cursor = Some(earlier.min(self.pages.len() - 1));
        } else {
            // Focus the next surviving sheet, or the preceding one at the end.
            let next = (cursor - earlier).min(self.pages.len() - 1);
            self.select_range(next, 1);
        }
    }

    pub(super) fn move_to(&mut self, at: usize) -> Result<()> {
        let remaining = self.pages.len() - self.selected.len();
        ensure!(
            at <= remaining,
            "Choose a position from 1 to {}.",
            remaining + 1
        );
        let mut picked = Vec::with_capacity(self.selected.len());
        let mut rest = Vec::with_capacity(self.pages.len());
        let mut selection = self.selected.iter().copied().peekable();
        for (i, page) in self.pages.drain(..).enumerate() {
            if selection.next_if_eq(&i).is_some() {
                picked.push(page);
            } else {
                rest.push(page);
            }
        }
        self.place_group(rest, at, picked);
        Ok(())
    }

    pub(super) fn expand(&mut self, paper: Option<Paper>) -> Result<()> {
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
        for (i, mut sheet) in self.pages.drain(..).enumerate() {
            if self.selected.contains(&i) {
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
        self.pages = next;
        self.selected = selection;
        self.anchor = self.selected.first().copied();
        self.cursor = self.anchor;
        Ok(())
    }

    pub(super) fn sources(&self) -> Vec<Arc<Source>> {
        let mut seen = HashSet::new();
        source_runs(&self.pages)
            .filter(|source| seen.insert(Arc::as_ptr(&source.doc)))
            .cloned()
            .collect()
    }

    pub(super) fn interleave(
        &mut self,
        front: &Arc<Source>,
        back: &Arc<Source>,
        reverse: bool,
    ) -> Result<()> {
        let (mut a, mut b, mut other) = (Vec::new(), Vec::new(), Vec::new());
        let mut at = None;
        for page in self.pages.drain(..) {
            if Arc::ptr_eq(&page.source.doc, &front.doc) {
                at.get_or_insert(other.len());
                a.push(page);
            } else if Arc::ptr_eq(&page.source.doc, &back.doc) {
                at.get_or_insert(other.len());
                b.push(page);
            } else {
                other.push(page);
            }
        }
        ensure!(
            !a.is_empty() && !b.is_empty(),
            "Choose two different sources."
        );
        if reverse {
            b.reverse();
        }
        let mut mixed = Vec::with_capacity(a.len() + b.len());
        let (mut a, mut b) = (a.into_iter(), b.into_iter());
        while a.len() + b.len() > 0 {
            mixed.extend(a.next());
            mixed.extend(b.next());
        }
        self.place_group(other, at.unwrap_or_default(), mixed);
        Ok(())
    }

    fn place_group(&mut self, mut rest: Vec<Sheet>, at: usize, group: Vec<Sheet>) {
        self.select_range(at, group.len());
        rest.splice(at..at, group);
        self.pages = rest;
    }
}
