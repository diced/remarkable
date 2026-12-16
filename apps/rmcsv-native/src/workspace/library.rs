use super::*;
use crate::session::{FileSort, Index, SortColumn, path};
mod columns;
mod file_row;
mod quick_open;
pub(super) use quick_open::QuickOpen;
mod navigation;
mod rows;
mod sidebar;
mod toolbar;
mod view;

// Catalog labels and queries are already lowercase. Split once per edit, not per row.
pub(super) fn word_filter(query: &str) -> impl Fn(&str) -> bool {
    let words: Vec<_> = query.split_whitespace().collect();
    move |label| words.iter().all(|word| label.contains(word))
}

const ROW_HEIGHT: f32 = 30.;
pub(super) const SELECTION_HEIGHT: f32 = 36.;
const FAVORITES: &str = ":favorites";
const TRASH: &str = ":trash";
const RECENT: &str = ":recent";
const OFFLINE: &str = ":offline";
const PLACES: [(&str, &str, &str); 5] = [
    ("", "My files", "Library"),
    (RECENT, "Recents", "Clock"),
    (FAVORITES, "Favorites", "Star"),
    (TRASH, "Trash", "Bin"),
    (OFFLINE, "Available Offline", "Offline"),
];

#[derive(Clone, Copy, PartialEq, gpui::Action)]
#[action(namespace = rmcsv, no_json)]
pub(super) struct GoToPlace(pub(super) &'static str);

pub(crate) fn go_menu(cx: &mut App) -> Menu {
    let mut items = vec![
        MenuItem::action("Back", crate::Back),
        MenuItem::action("Forward", crate::Forward),
        MenuItem::action("Go to Page…", crate::GoToPage),
        MenuItem::separator(),
    ];
    for (i, (id, name, _)) in PLACES.into_iter().enumerate() {
        let action = GoToPlace(id);
        let shortcut = format!("secondary-{}", i + 1);
        cx.bind_keys([KeyBinding::new(&shortcut, action, Some("Workspace"))]);
        items.push(MenuItem::action(name, action));
    }
    Menu::new("Go").items(items)
}

const KINDS: [(&str, &str); 5] = [
    ("", "All types"),
    ("notebook", "Notebooks"),
    ("pdf", "PDFs"),
    ("epub", "EPUBs"),
    ("folder", "Folders"),
];

#[derive(Default)]
struct Location {
    id: String,
    trash: bool,
    query: String,
    filter: usize,
    return_to: Option<String>,
    scroll: UniformListScrollHandle,
    before_filter: Pixels,
}

impl Location {
    fn filtered(&self) -> bool {
        self.filter != 0 || !self.query.trim().is_empty()
    }

    fn filters_changed(&mut self, was_filtered: bool) {
        let filtered = self.filtered();
        if !was_filtered && !filtered {
            return;
        }
        if !was_filtered {
            self.before_filter = self.scroll.0.borrow().base_handle.offset().y;
        }
        self.scroll = UniformListScrollHandle::new();
        if !filtered {
            self.restore_position();
        }
    }

    fn restore_position(&mut self) {
        let y = std::mem::take(&mut self.before_filter);
        self.scroll
            .0
            .borrow()
            .base_handle
            .set_offset(point(px(0.), y));
    }

    fn reset_scroll(&mut self) {
        self.before_filter = px(0.);
        self.scroll = UniformListScrollHandle::new();
    }
}

#[derive(Default)]
pub(super) struct LibraryView {
    pub(super) selected: HashSet<String>,
    pub(super) opening_ticket: Option<u64>,
    pub(super) width: f32,
    resizing: bool,
    pub(super) index: Arc<Index>,
    pub(super) hidden: bool,
    title: String,
    location: Location,
    history: Vec<Location>,
    forward: Vec<Location>,
    pub(super) sort: Option<FileSort>,
    anchor: Option<usize>,
    contiguous: bool,
    cursor: Option<usize>,
    pub(super) docs: Arc<[Document]>,
    rows: Vec<usize>,
    offline_revision: Option<u64>,
    offline_selection: HashSet<String>,
    by_date: Option<rows::DateOrder>,
    tree: Vec<(usize, usize, bool)>,
    collapsed: HashSet<String>,
    sidebar_scroll: UniformListScrollHandle,
}

impl LibraryView {
    const MIN_WIDTH: f32 = 150.;
    const MAX_WIDTH: f32 = 340.;

    pub(super) fn new(width: f32) -> Self {
        Self {
            width: if width >= Self::MIN_WIDTH {
                width.min(Self::MAX_WIDTH)
            } else {
                200.
            },
            ..Default::default()
        }
    }

    pub(super) fn parent(&self) -> String {
        if self.location.id.starts_with(':') || self.in_trash() {
            String::new()
        } else {
            self.location.id.clone()
        }
    }

    pub(super) fn in_trash(&self) -> bool {
        self.location.trash
    }

    pub(super) fn in_recents(&self) -> bool {
        self.location.id == RECENT
    }

    fn virtual_folder(&self) -> bool {
        matches!(self.location.id.as_str(), FAVORITES | RECENT | OFFLINE)
    }

    pub(super) fn offline_changed(&self, session: &Session) -> bool {
        self.location.id == OFFLINE
            && (self.offline_revision != session.offline.revision()
                || !self.offline_selection.is_empty() && !session.offline.checking())
    }

    pub(super) fn can_reveal(&self) -> bool {
        !self.location.query.trim().is_empty() || self.virtual_folder()
    }

    pub(super) fn clear_selection(&mut self) {
        self.offline_selection.clear();
        self.selected.clear();
        self.contiguous = false;
        self.anchor = None;
        self.cursor = None;
    }

    pub(super) fn select_all(&mut self) {
        self.offline_selection.clear();
        self.selected = self.rows.iter().map(|&i| self.docs[i].id.clone()).collect();
        self.contiguous = true;
        self.anchor = (!self.rows.is_empty()).then_some(0);
        self.cursor = self.rows.len().checked_sub(1);
    }

    fn row(&self, index: usize) -> Option<&Document> {
        self.rows.get(index).map(|&i| &self.docs[i])
    }

    pub(super) fn selected_rows(&self) -> impl Iterator<Item = &Document> {
        let rows = match (self.selected.len(), self.cursor) {
            (0, _) => &[][..],
            (1, Some(i)) if self.row(i).is_some_and(|d| self.selected.contains(&d.id)) => {
                &self.rows[i..=i]
            }
            _ => &self.rows,
        };
        rows.iter()
            .map(|&i| &self.docs[i])
            .filter(|d| self.selected.contains(&d.id))
    }

    pub(super) fn single_selected(&self) -> Option<&Document> {
        if self.selected.len() == 1 {
            self.selected_rows().next()
        } else {
            None
        }
    }

    pub(super) fn has_inherited_trash(&self) -> bool {
        self.in_trash() && self.selected_rows().any(|d| d.inherited_trash)
    }

    pub(super) fn selected_ancestor(&self, id: &str) -> bool {
        let mut current = id;
        while let Some(&i) = self.index.folder_index.get(current) {
            if self.selected.contains(current) {
                return true;
            }
            current = &self.docs[i].parent;
        }
        false
    }

    pub(super) fn reset_sort_scroll(&mut self) {
        self.location.reset_scroll();
        self.scroll_to_cursor();
    }

    fn set_index(&mut self, docs: &[Document], index: &Arc<Index>) {
        if Arc::ptr_eq(&self.index, index) {
            return;
        }
        self.index = index.clone();
        let exists = |place: &Location| {
            place.id.is_empty()
                || place.id.starts_with(':')
                || self
                    .index
                    .folder_index
                    .get(&place.id)
                    .is_some_and(|&i| docs[i].trash == place.trash)
        };
        self.history.retain(exists);
        self.forward.retain(exists);
        if !exists(&self.location) {
            self.location.id = if self.in_trash() {
                TRASH.into()
            } else {
                String::new()
            };
            self.location.reset_scroll();
            self.clear_selection();
        }
        self.collapsed
            .retain(|id| self.index.folder_index.contains_key(id));
        self.rebuild_tree(docs);
    }

    fn rebuild_tree(&mut self, docs: &[Document]) {
        self.tree.clear();
        let folders = |parent| {
            self.index
                .children(parent)
                .iter()
                .copied()
                .rev()
                .filter(|&i| docs[i].kind == "folder" && !docs[i].trash)
        };
        let mut stack: Vec<_> = folders(None).map(|i| (i, 0)).collect();
        while let Some((i, depth)) = stack.pop() {
            let mut children = folders(Some(i)).peekable();
            let branch = children.peek().is_some();
            self.tree.push((i, depth, branch));
            if branch && !self.collapsed.contains(&docs[i].id) {
                stack.extend(children.map(|child| (child, depth + 1)));
            }
        }
    }

    fn reveal_location(&mut self, docs: &[Document]) {
        if self.in_trash() || !self.index.folder_index.contains_key(&self.location.id) {
            return;
        }
        let mut changed = false;
        let mut current = &self.location.id;
        while let Some(&i) = self.index.folder_index.get(current) {
            current = &docs[i].parent;
            changed |= self.collapsed.remove(current);
        }
        if changed {
            self.rebuild_tree(docs);
        }
        if let Some(index) = self
            .tree
            .iter()
            .position(|&(i, ..)| docs[i].id == self.location.id)
        {
            self.sidebar_scroll
                .scroll_to_item(index, ScrollStrategy::Nearest);
        }
    }

    fn set_rows(&mut self, docs: &Arc<[Document]>, rows: Vec<usize>) {
        if self.selected.len() == 1 {
            // A single focused item doesn't need an index of the entire folder.
            let id = self.selected.iter().next().unwrap();
            self.cursor = rows.iter().position(|&i| docs[i].id == *id);
            self.anchor = self.cursor;
            if self.cursor.is_none() {
                self.selected.clear();
            }
        } else if !self.selected.is_empty() {
            // Keep only the selected IDs that are still visible. Sorting a
            // handful of files shouldn't build a second index of the library.
            let anchor = self.anchor.and_then(|ix| self.row(ix)).map(|d| &d.id);
            let cursor = self.cursor.and_then(|ix| self.row(ix)).map(|d| &d.id);
            let mut retained = HashSet::with_capacity(self.selected.len().min(rows.len()));
            let (mut next_anchor, mut next_cursor) = (None, None);
            for (pos, &i) in rows.iter().enumerate() {
                let id = &docs[i].id;
                if !self.selected.contains(id) {
                    continue;
                }
                if anchor == Some(id) {
                    next_anchor = Some(pos);
                }
                if cursor == Some(id) {
                    next_cursor = Some(pos);
                }
                retained.insert(id);
                if retained.len() == self.selected.len() {
                    break;
                }
            }
            self.selected.retain(|id| retained.contains(id));
            (self.anchor, self.cursor) = (next_anchor, next_cursor);
        }
        // A sort or sync may have moved previously adjacent rows apart.
        self.contiguous = self.selected.len() == 1;
        self.docs = docs.clone();
        self.rows = rows;
        self.repair_cursor();
    }

    pub(super) fn scroll_to_cursor(&self) {
        if let Some(i) = self.cursor {
            self.location
                .scroll
                .scroll_to_item(i, ScrollStrategy::Nearest);
        }
    }

    fn repair_cursor(&mut self) {
        if self.selected.is_empty() {
            self.cursor = None;
            self.anchor = None;
        } else {
            if self.cursor.is_none() {
                self.cursor = self.anchor.or_else(|| {
                    self.rows
                        .iter()
                        .position(|&i| self.selected.contains(&self.docs[i].id))
                });
            }
            self.anchor = self.anchor.or(self.cursor);
        }
    }
}
