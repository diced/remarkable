//! Share decrypted documents only while another window still owns them.
use super::{Book, Document, Library};
use std::{
    collections::BTreeMap,
    sync::{Arc, Weak},
};

#[derive(Default)]
pub(super) struct OpenBooks(BTreeMap<String, OpenBook>);

struct OpenBook {
    generation: u64,
    content_revision: u64,
    metadata_revision: u64,
    book: Weak<Book>,
}

impl OpenBook {
    fn matches(&self, generation: u64, item: &Document) -> bool {
        // A metadata-only edit changes the original .rmdoc export.
        self.generation == generation
            && !item.pending
            && self.content_revision == item.content_revision
            && self.metadata_revision == item.metadata_revision
    }
}

impl OpenBooks {
    fn reader(&self, generation: u64, item: &Document) -> Option<&Weak<Book>> {
        self.0
            .get(&item.id)
            .filter(|entry| entry.matches(generation, item))
            .map(|entry| &entry.book)
    }

    pub(super) fn target(&self, generation: u64, item: &Document) -> crate::handwriting::Target {
        let mut target = crate::handwriting::Target::from(item);
        target.open = self.reader(generation, item).cloned();
        target
    }

    pub(super) fn get(&self, generation: u64, item: &Document) -> Option<Arc<Book>> {
        self.reader(generation, item)?.upgrade()
    }

    pub(super) fn retain(&mut self, generation: u64, library: &Library) {
        self.0.retain(|id, entry| {
            entry.book.strong_count() > 0
                && library
                    .find(id)
                    .is_some_and(|item| entry.matches(generation, item))
        });
    }

    pub(super) fn register(
        &mut self,
        generation: u64,
        item: &Document,
        book: Arc<Book>,
    ) -> Arc<Book> {
        if item.pending
            || item.content_revision == 0
            || item.metadata_revision == 0
            || book.preview_error.is_some()
        {
            return book;
        }
        if let Some(open) = self.get(generation, item) {
            return open;
        }
        self.0.retain(|_, entry| entry.book.strong_count() > 0);
        self.0.insert(
            item.id.clone(),
            OpenBook {
                generation,
                content_revision: item.content_revision,
                metadata_revision: item.metadata_revision,
                book: Arc::downgrade(&book),
            },
        );
        book
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::documents::Format;

    fn item() -> Document {
        Document {
            id: "n".into(),
            kind: "notebook".into(),
            content_revision: 5,
            metadata_revision: 7,
            ..Default::default()
        }
    }

    fn book(metadata: &[u8]) -> Arc<Book> {
        Arc::new(
            Book::open(
                "n",
                BTreeMap::from([
                    ("n.content".into(), br#"{"pageCount":1}"#.to_vec()),
                    ("n.metadata".into(), metadata.to_vec()),
                ]),
            )
            .unwrap(),
        )
    }

    #[test]
    fn unrelated_refresh_shares_only_while_a_reader_still_owns_the_book() {
        let mut open = OpenBooks::default();
        let item = item();
        let reader = open.register(1, &item, book(b"{}"));
        let library = Library {
            revision: 9,
            docs: [item.clone()].into(),
            ..Default::default()
        };
        open.retain(1, &library);
        assert!(Arc::ptr_eq(&reader, &open.get(1, &item).unwrap()));
        assert_eq!(Arc::strong_count(&reader), 1);
        drop(reader);
        assert!(open.get(1, &item).is_none());
    }

    #[test]
    fn indexing_follows_the_exact_open_reader_without_retaining_it() {
        let mut open = OpenBooks::default();
        let reader = open.register(1, &item(), book(b"{}"));
        let target = open.target(1, &item());
        let weak = target.open.unwrap();
        assert!(Arc::ptr_eq(&reader, &weak.upgrade().unwrap()));
        assert!(open.target(2, &item()).open.is_none());
        let mut changed = item();
        changed.content_revision += 1;
        assert!(open.target(1, &changed).open.is_none());
        let mut renamed = item();
        renamed.metadata_revision += 1;
        assert!(open.target(1, &renamed).open.is_none());
        drop(reader);
        assert!(weak.upgrade().is_none());
    }

    #[test]
    fn identical_ids_and_revisions_never_share_across_logins() {
        let mut open = OpenBooks::default();
        let first = open.register(1, &item(), book(b"{}"));
        assert!(open.get(2, &item()).is_none());
        let second = open.register(2, &item(), book(b"{}"));
        assert!(!Arc::ptr_eq(&first, &second));
        assert!(Arc::ptr_eq(&second, &open.get(2, &item()).unwrap()));
        assert!(open.get(1, &item()).is_none());
    }

    #[test]
    fn pending_changed_and_removed_books_are_not_shared() {
        let mut open = OpenBooks::default();
        let _reader = open.register(1, &item(), book(b"{}"));
        let mut changed = item();
        changed.content_revision += 1;
        assert!(open.get(1, &changed).is_none());
        let mut pending = item();
        pending.pending = true;
        assert!(open.get(1, &pending).is_none());
        open.retain(1, &Library::default());
        assert!(open.get(1, &item()).is_none());
        let _pending = open.register(1, &pending, book(b"{}"));
        assert!(open.get(1, &item()).is_none());
    }

    #[test]
    fn metadata_only_edits_replace_new_archives_and_preserve_open_snapshots() {
        fn assert_metadata(doc: &Book, expected: &[u8]) {
            let archive = doc
                .export(Format::Rmdoc, &[], "Test", |_, _| Ok(()))
                .unwrap();
            assert!(archive.bytes.windows(expected.len()).any(|w| w == expected));
        }

        let mut open = OpenBooks::default();
        let mut item = item();
        let old = open.register(1, &item, book(br#"{"version":1}"#));
        item.metadata_revision += 1;
        assert!(open.get(1, &item).is_none());
        let current = open.register(1, &item, book(br#"{"version":2}"#));
        assert!(Arc::ptr_eq(&current, &open.get(1, &item).unwrap()));
        assert_metadata(&current, br#"{"version":2}"#);
        assert_metadata(&old, br#"{"version":1}"#);
    }
}
