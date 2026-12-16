use super::Session;
use crate::ui::{Appearance, Debounce};
use gpui::Context;
use serde::{Deserialize, Serialize};
use std::{
    collections::{BTreeMap, BTreeSet},
    io::{self, Write},
    path::Path,
    time::Duration,
};

#[derive(Serialize, Deserialize, Default)]
#[serde(default)]
pub struct Preferences {
    pub appearance: Appearance,
    pub index_schedule: super::Schedule,
    pub index_on_battery: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub ink_sync_vault: Option<String>,
    pub sidebar_width: f32,
    pub thumbnails: bool,
    pub positions: BTreeMap<String, String>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub(super) page_offsets: BTreeMap<String, [f32; 2]>,
    pub recents: Vec<String>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub(super) bookmarks: BTreeMap<String, BTreeSet<String>>,
    pub zoom: f32,
    sort: FileSort,
    recent_sort: Option<FileSort>,
}

#[derive(Clone, Copy, PartialEq, Serialize, Deserialize)]
pub enum SortColumn {
    Name,
    Modified,
}

#[derive(Clone, Copy, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct FileSort {
    pub column: SortColumn,
    name_descending: bool,
    modified_descending: bool,
}

impl Default for FileSort {
    fn default() -> Self {
        Self {
            column: SortColumn::Name,
            name_descending: false,
            modified_descending: true,
        }
    }
}

impl FileSort {
    pub fn descending(self) -> bool {
        match self.column {
            SortColumn::Name => self.name_descending,
            SortColumn::Modified => self.modified_descending,
        }
    }

    fn select(&mut self, column: SortColumn) {
        if self.column == column {
            let direction = match column {
                SortColumn::Name => &mut self.name_descending,
                SortColumn::Modified => &mut self.modified_descending,
            };
            *direction = !*direction;
        }
        self.column = column;
    }
}

impl Preferences {
    pub const RECENT_LIMIT: usize = 100;
    const FILE: &str = "view.json";

    pub fn page_offset(&self, book: &str) -> [f32; 2] {
        self.page_offsets.get(book).copied().unwrap_or_default()
    }

    pub fn record_position(&mut self, book: &str, page: &str, offset: [f32; 2]) -> bool {
        let moved = self.positions.get(book).is_none_or(|id| id != page);
        if moved {
            self.positions.insert(book.into(), page.into());
        }
        if offset == self.page_offset(book) {
            return moved;
        }
        if offset == [0.; 2] {
            self.page_offsets.remove(book);
        } else if let Some(previous) = self.page_offsets.get_mut(book) {
            *previous = offset;
        } else {
            self.page_offsets.insert(book.into(), offset);
        }
        true
    }

    pub fn bookmarked(&self, book: &str, page: &str) -> bool {
        self.bookmarks
            .get(book)
            .is_some_and(|pages| pages.contains(page))
    }

    // Resolve stable page IDs in the current document order. With no marks,
    // opening Export or the bookmarks rail needn't walk a large document.
    pub fn bookmarked_pages<'a>(
        &'a self,
        book: &str,
        pages: &'a [crate::documents::Page],
    ) -> impl Iterator<Item = usize> + 'a {
        self.bookmarks
            .get(book)
            .into_iter()
            .flat_map(move |marked| {
                pages
                    .iter()
                    .enumerate()
                    .filter_map(move |(index, page)| marked.contains(&page.id).then_some(index))
            })
    }

    pub(super) fn load(dir: &Path) -> Self {
        std::fs::read(dir.join(Self::FILE))
            .ok()
            .and_then(|data| serde_json::from_slice(&data).ok())
            .unwrap_or_default()
    }

    fn persist(&self, dir: &Path) -> io::Result<()> {
        let mut tmp = tempfile::NamedTempFile::new_in(dir)?;
        tmp.write_all(&serde_json::to_vec(self)?)?;
        tmp.persist(dir.join(Self::FILE))?;
        Ok(())
    }

    // Recents follows the order files were opened until a header is selected.
    pub fn sort_order(&self, recents: bool) -> Option<FileSort> {
        if recents {
            self.recent_sort
        } else {
            Some(self.sort)
        }
    }

    pub fn choose_sort(&mut self, recents: bool, column: Option<SortColumn>) {
        if recents {
            match (column, &mut self.recent_sort) {
                (Some(column), Some(order)) => order.select(column),
                (Some(column), None) => {
                    self.recent_sort = Some(FileSort {
                        column,
                        ..Default::default()
                    })
                }
                (None, _) => self.recent_sort = None,
            }
        } else if let Some(column) = column {
            self.sort.select(column);
        }
    }
}

pub struct BookmarksChanged(pub String);
impl gpui::EventEmitter<BookmarksChanged> for Session {}

impl Session {
    pub fn toggle_bookmark(&mut self, book: &str, page: &str, cx: &mut Context<Self>) {
        let pages = self.prefs.bookmarks.entry(book.into()).or_default();
        if !pages.remove(page) {
            pages.insert(page.into());
        } else if pages.is_empty() {
            self.prefs.bookmarks.remove(book);
        }
        self.save_settings(cx);
        cx.emit(BookmarksChanged(book.into()));
    }

    pub fn record_open(&mut self, id: String, cx: &mut Context<Self>) {
        let recents = &mut self.prefs.recents;
        if recents.first() == Some(&id) {
            return;
        }
        recents.retain(|other| *other != id);
        recents.insert(0, id);
        recents.truncate(Preferences::RECENT_LIMIT);
        self.save_settings(cx);
        self.recents_revision += 1;
        cx.notify();
    }

    // Record interactions immediately across windows. Coalesce disk writes
    // while scrolling and flush once on quit, regardless of window order.
    pub fn save_settings(&mut self, cx: &mut Context<Self>) {
        if !self.remember || self.client.is_none() {
            return;
        }
        Debounce::schedule(
            &mut self.settings_due,
            Duration::from_millis(900),
            cx,
            |s, cx| {
                s.flush_settings();
                if s.error.is_some() {
                    cx.notify();
                }
            },
        );
    }

    pub(super) fn flush_settings(&mut self) {
        if self.settings_due.take().is_none() || !self.remember || self.client.is_none() {
            return;
        }
        if self.prefs.persist(&self.dir).is_err() && self.notice().is_none() {
            self.error = Some("Couldn’t save your view settings on this computer.".into());
        }
    }
}
