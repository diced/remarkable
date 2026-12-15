//! Drafts share source documents. Count the buffers kept alive solely by
//! history, once per document even when hundreds of sheets reference it.
use super::{Draft, Editor, source_runs};
use std::{collections::HashSet, sync::Arc};

fn same_pages(a: &Draft, b: &Draft) -> bool {
    a.pages.len() == b.pages.len()
        && a.pages.iter().zip(&b.pages).all(|(a, b)| {
            Arc::ptr_eq(&a.source.doc, &b.source.doc)
                && a.page == b.page
                && a.bounds == b.bounds
                && a.margins == b.margins
                && a.half == b.half
                && a.paper == b.paper
        })
}

impl Editor {
    pub(super) fn replace(&mut self, mut next: Draft) {
        if same_pages(&self.draft, &next) {
            // Same-position drops and unchanged crops can update selection
            // without making a saved PDF dirty or losing a pending redo.
            next.version = self.draft.version;
            self.draft = next;
        } else {
            self.last_version += 1;
            next.version = self.last_version;
            self.redo.clear();
            self.undo
                .push_back(std::mem::replace(&mut self.draft, next));
            self.trim_history();
        }
        self.changed();
    }

    pub(super) fn trim_history(&mut self) {
        let mut documents: HashSet<_> = source_runs(&self.draft.pages)
            .map(|source| Arc::as_ptr(&source.doc))
            .collect();
        let mut pages = 0;
        let mut bytes = 0;
        // Walk outward from the current draft. A single removal may itself
        // exceed the budget. Keep the immediate undo and redo available.
        for depth in 0..self.undo.len().max(self.redo.len()) {
            let previous_bytes = bytes;
            let nearby = [
                self.undo.iter().nth_back(depth),
                self.redo.iter().nth_back(depth),
            ];
            for draft in nearby.into_iter().flatten() {
                pages += draft.pages.len();
                for source in source_runs(&draft.pages) {
                    let doc = &source.doc;
                    if documents.insert(Arc::as_ptr(doc)) {
                        bytes += doc.source_bytes();
                    }
                }
            }
            if depth >= 24
                || pages > 80_000
                || (depth > 0 && bytes > 256 << 20 && bytes > previous_bytes)
            {
                self.undo.drain(..self.undo.len().saturating_sub(depth));
                self.redo.drain(..self.redo.len().saturating_sub(depth));
                break;
            }
        }
    }
}
