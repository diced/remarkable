use super::*;
use std::cmp::Reverse;

#[derive(Clone, Copy, PartialEq)]
enum Scope {
    All,
    Documents,
    Children(Option<usize>),
}

// Cache only one date ordering per window. History never retains large lists.
// The same folder can be searched, filtered and re-sorted without sorting it again.
pub(super) struct DateOrder {
    scope: Scope,
    rows: Vec<usize>,
}

impl LibraryView {
    // A sort cannot add or remove files. Only the two positions used by
    // keyboard selection need to follow their documents to the new order.
    pub(in crate::workspace) fn reorder(&mut self, session: &Session) {
        self.sort = session.prefs.sort_order(self.in_recents());
        let rows = self.visible_rows(&self.docs.clone(), session);
        let position = |old: usize| {
            let doc = self.rows.get(old)?;
            rows.iter().position(|i| i == doc)
        };
        self.anchor = self.anchor.and_then(position);
        self.cursor = self.cursor.and_then(position);
        self.contiguous = self.selected.len() == 1;
        self.rows = rows;
    }

    fn recent_rows(&self, docs: &[Document], recents: &[String]) -> Vec<usize> {
        // The catalog is in ID order. Look up at most 100 files instead of
        // hashing every document in the library on every visit to Recents.
        let mut rows: Vec<_> = recents
            .iter()
            .take(crate::session::Preferences::RECENT_LIMIT)
            .filter_map(|id| docs.binary_search_by(|d| d.id.cmp(id)).ok())
            .collect();
        if let Some(order) = self.sort {
            rows.sort_unstable_by_key(|&i| self.index.name_rank[i]);
            match (order.column, order.descending()) {
                (SortColumn::Modified, true) => rows.sort_by_key(|&i| Reverse(docs[i].modified)),
                (SortColumn::Modified, false) => rows.sort_by_key(|&i| docs[i].modified),
                (SortColumn::Name, true) => rows.reverse(),
                (SortColumn::Name, false) => (),
            }
        }
        rows
    }

    pub(super) fn visible_rows(&mut self, docs: &Arc<[Document]>, session: &Session) -> Vec<usize> {
        if !Arc::ptr_eq(&self.docs, docs) {
            self.by_date = None;
        }
        let loc = &self.location;
        if loc.id == OFFLINE {
            self.offline_revision = session.offline.revision();
            if self.offline_revision.is_none() {
                return Vec::new();
            }
        }
        let query = search_text(loc.query.trim());
        let matches_words = word_filter(&query);
        let matches = |&i: &usize| {
            let d = &docs[i];
            d.trash == loc.trash
                && (loc.filter == 0 || d.kind == KINDS[loc.filter].0)
                && matches_words(&self.index.labels[i].text)
                && (loc.id != FAVORITES || d.pinned)
                && (loc.id != OFFLINE
                    || (d.content_revision > 0 && session.offline.contains(&d.id)))
        };
        if self.in_recents() {
            let mut rows = self.recent_rows(docs, &session.prefs.recents);
            rows.retain(matches);
            return rows;
        }
        let scope = match loc.id.as_str() {
            FAVORITES => Scope::All,
            OFFLINE => Scope::Documents,
            "" | TRASH if !query.is_empty() => Scope::All,
            id => Scope::Children(self.index.folder_index.get(id).copied()),
        };
        let named = match scope {
            Scope::All => self.index.by_name.as_slice(),
            Scope::Documents => self.index.documents.as_ref(),
            Scope::Children(parent) => self.index.children(parent),
        };
        let order = self.sort.unwrap_or_default();
        let candidates = if order.column == SortColumn::Modified {
            if self
                .by_date
                .as_ref()
                .is_some_and(|cached| cached.scope != scope)
            {
                self.by_date = None;
            }
            &self
                .by_date
                .get_or_insert_with(|| {
                    let mut rows = named.to_vec();
                    rows.sort_by_key(|&i| Reverse(docs[i].modified));
                    DateOrder { scope, rows }
                })
                .rows[..]
        } else {
            named
        };
        // Preserve the existing ordering within folders and files. A
        // single-kind filter already produces a single group.
        let mut rows = Vec::with_capacity(candidates.len());
        let mut folders = Vec::new();
        for i in candidates.iter().copied().filter(matches) {
            if loc.filter == 0 && docs[i].kind == "folder" {
                folders.push(i);
            } else {
                rows.push(i);
            }
        }
        let folder_count = folders.len();
        rows.extend(folders);
        match (order.column, order.descending()) {
            (SortColumn::Name, true) => rows.reverse(),
            (SortColumn::Modified, false) => {
                rows.reverse();
                // Equal dates retain name order within each group.
                let (folders, files) = rows.split_at_mut(folder_count);
                for group in [folders, files] {
                    for ties in group.chunk_by_mut(|&i, &j| docs[i].modified == docs[j].modified) {
                        ties.reverse();
                    }
                }
            }
            _ => rows.rotate_right(folder_count),
        }
        rows
    }
}
