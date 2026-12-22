//! One encrypted posting list per document. The same index serves Find,
//! library search and the background worker, scoped to this signed-in session.
use super::{Line, Query, Target, Word, matching::gram};
use serde::{Deserialize, Serialize};
use std::{
    borrow::Cow,
    collections::HashMap,
    sync::{Arc, Mutex, OnceLock},
};

#[derive(Serialize, Deserialize)]
pub(super) struct Sheet {
    pub page: usize,
    pub key: [u8; 32],
    pub lines: Arc<[Line]>,
    pub folded: Box<str>,
    pub skipped: bool,
}

pub(super) fn sheet_text(lines: &[Line]) -> Cow<'_, str> {
    match lines {
        [line] => Cow::Borrowed(&line.text),
        _ => Cow::Owned(
            lines
                .iter()
                .map(|l| l.text.as_str())
                .collect::<Vec<_>>()
                .join(" "),
        ),
    }
}

impl Sheet {
    pub fn new(page: usize, key: [u8; 32], lines: Arc<[Line]>) -> Self {
        let folded = sheet_text(&lines).to_lowercase().into_boxed_str();
        Self {
            page,
            key,
            lines,
            folded,
            skipped: false,
        }
    }

    pub fn bytes(&self) -> usize {
        size_of::<Self>()
            + self.folded.len()
            + self
                .lines
                .iter()
                .map(|line| {
                    size_of::<Line>()
                        + line.text.len()
                        + size_of::<Word>() * line.words.len()
                        + line
                            .alternatives
                            .iter()
                            .map(|s| size_of::<String>() + s.len())
                            .sum::<usize>()
                })
                .sum::<usize>()
    }
}

#[derive(Serialize, Deserialize, Default)]
pub(super) struct Record {
    pub source: [u8; 32],
    pub complete: bool,
    pub skipped: bool,
    // Stored alongside the local format version so older records can still
    // be decoded as page checkpoints without changing their Postcard layout.
    #[serde(skip)]
    pub order_v2: bool,
    pub pages: Vec<Arc<Sheet>>,
    #[serde(with = "deltas")]
    postings: Vec<u32>,
    #[serde(skip)]
    bytes: OnceLock<usize>,
    #[serde(skip)]
    presence: OnceLock<Presence>,
}

// Checkpoints and portable records can use an older page order. Only the
// fingerprint of a sheet in today's document can select its recognized lines.
pub(super) struct PriorPages<'a> {
    by_key: HashMap<[u8; 32], &'a Arc<Sheet>>,
    pub last: usize,
}

impl<'a> PriorPages<'a> {
    pub fn new(prior: Option<&'a Record>) -> Self {
        let mut by_key = HashMap::new();
        if let Some(record) = prior {
            by_key.extend(record.pages.iter().map(|sheet| (sheet.key, sheet)));
        }
        let last = by_key.values().map(|s| s.page).max().unwrap_or_default();
        Self { by_key, last }
    }

    pub fn get(&self, page: usize, key: [u8; 32]) -> Option<Arc<Sheet>> {
        let &sheet = self.by_key.get(&key)?;
        if sheet.page == page {
            return Some(sheet.clone());
        }
        let mut reordered = Sheet::new(page, key, sheet.lines.clone());
        reordered.skipped = sheet.skipped;
        Some(Arc::new(reordered))
    }
}

// Adjacent sorted postings differ by very little. Postcard encodes these
// differences as short varints. Keep the in-memory array directly searchable.
mod deltas {
    use serde::{Deserialize, Deserializer, Serializer};

    pub fn serialize<S: Serializer>(values: &[u32], serializer: S) -> Result<S::Ok, S::Error> {
        let mut last = 0;
        serializer.collect_seq(values.iter().map(|&value| {
            let delta = value - last;
            last = value;
            delta
        }))
    }

    pub fn deserialize<'de, D: Deserializer<'de>>(deserializer: D) -> Result<Vec<u32>, D::Error> {
        let mut values = Vec::<u32>::deserialize(deserializer)?;
        let mut last = 0u32;
        for delta in &mut values {
            last = last
                .checked_add(*delta)
                .ok_or_else(|| serde::de::Error::custom("Invalid posting"))?;
            *delta = last;
        }
        Ok(values)
    }
}

// Each posting packs a three-byte substring hash and a sheet number.
// The document reader caps page counts at 20,000. Hash collisions only
// cost a candidate check; the original text decides every match.
impl Record {
    pub fn new(source: [u8; 32]) -> Self {
        Self {
            source,
            ..Default::default()
        }
    }

    pub fn build(&mut self) {
        self.build_reusing(None);
    }

    // A posting stores a vector offset. Keep it only when the very same
    // sheet is still at that offset. Partial checkpoints can lack postings
    // entirely, and small books or broad edits are cheaper to rebuild.
    fn reusable(&self, previous: Self) -> Option<(Vec<bool>, Vec<u32>)> {
        let count = self.pages.len();
        if !previous.complete || count < 16 || count != previous.pages.len() {
            return None;
        }
        let same: Vec<_> = self
            .pages
            .iter()
            .zip(&previous.pages)
            .map(|(a, b)| Arc::ptr_eq(a, b))
            .collect();
        if same.iter().filter(|&&unchanged| !unchanged).count() > count / 4 {
            return None;
        }
        let mut retained = previous.postings;
        retained.retain(|p| same.get((p & 0xffff) as usize) == Some(&true));
        Some((same, retained))
    }

    pub fn build_reusing(&mut self, previous: Option<Self>) {
        let (same, mut retained) = previous
            .and_then(|old| self.reusable(old))
            .unwrap_or_default();
        self.bytes.take();
        self.presence.take();
        self.postings.clear();
        for (id, sheet) in self.pages.iter().enumerate() {
            if same.get(id) == Some(&true) {
                continue;
            }
            let mut add = |text: &str| {
                self.postings
                    .extend(text.as_bytes().windows(3).map(|g| gram(g) | id as u32))
            };
            add(&sheet.folded);
            for text in sheet.lines.iter().flat_map(|line| &line.alternatives) {
                add(&text.to_lowercase());
            }
        }
        self.postings.sort_unstable();
        self.postings.dedup();
        if !retained.is_empty() {
            // The stable sort merges two sorted runs with disjoint sheet IDs.
            retained.append(&mut self.postings);
            retained.sort();
            self.postings = retained;
        }
        self.postings.shrink_to_fit();
    }

    fn list(&self, key: u32) -> &[u32] {
        let start = self.postings.partition_point(|p| *p < key);
        let len = self.postings[start..].partition_point(|p| *p <= (key | 0xffff));
        &self.postings[start..start + len]
    }

    pub fn candidates(&self, query: &Query) -> impl Iterator<Item = usize> {
        let grams = &query.grams;
        let mut all = 0;
        let (a, b) = if grams.is_empty() {
            all = self.pages.len();
            (&[][..], &[][..])
        } else if query.fuzzy {
            // One edit cannot destroy both of two disjoint trigrams.
            grams
                .iter()
                .zip(&grams[3..])
                .map(|(&left, &right)| (self.list(left), self.list(right)))
                .min_by_key(|(l, r)| l.len() + r.len())
                .expect("fuzzy queries have at least six letters")
        } else {
            let mut best = self.list(grams[0]);
            for &key in &grams[1..] {
                if best.is_empty() {
                    break;
                }
                let list = self.list(key);
                if list.len() < best.len() {
                    best = list;
                }
            }
            (best, &[][..])
        };
        // Each list is already unique and in sheet order. Merge only as
        // far as the caller needs, including for capped Quick Open results.
        let [mut left, mut right] =
            [a, b].map(|list| list.iter().map(|p| (p & 0xffff) as usize).peekable());
        (0..all).chain(std::iter::from_fn(move || {
            let page = left.peek().into_iter().chain(right.peek()).copied().min()?;
            left.next_if_eq(&page);
            right.next_if_eq(&page);
            Some(page)
        }))
    }

    fn index_bytes(&self) -> usize {
        size_of::<Self>() + self.postings.len() * size_of::<u32>()
    }

    pub fn bytes(&self) -> usize {
        *self.bytes.get_or_init(|| {
            self.index_bytes() + self.pages.iter().map(|s| s.bytes()).sum::<usize>()
        })
    }
}

// Compact per-document presence map for an open library search. Hash
// collisions can cause an extra disk read, never an omitted match.
#[derive(Clone, Default)]
pub(super) struct Presence(Arc<[u8]>);

impl Presence {
    fn size(record: &Record) -> usize {
        (record.postings.len() / 4)
            .clamp(32, 8192)
            .next_power_of_two()
    }

    pub fn new(record: &Record, budget: &mut usize) -> Self {
        let len = Self::size(record);
        if len > *budget {
            return Self::default();
        }
        *budget -= len;
        // All search windows can share this table while the book is cached.
        // An open search only needs the table if the full record is evicted.
        record
            .presence
            .get_or_init(|| {
                let mut bits = vec![0; len];
                for &posting in &record.postings {
                    let hash = (posting >> 16) as usize;
                    bits[(hash >> 3) & (len - 1)] |= 1 << (hash & 7);
                }
                Self(bits.into())
            })
            .clone()
    }

    pub fn may_match(&self, query: &Query) -> bool {
        if self.0.is_empty() {
            return true;
        }
        let present = |&key: &u32| {
            let hash = (key >> 16) as usize;
            self.0[(hash >> 3) & (self.0.len() - 1)] & (1 << (hash & 7)) != 0
        };
        let grams = &query.grams;
        if query.fuzzy {
            // Same disjoint pairs as Record::candidates. A single edit
            // can destroy one member of a pair, but never both.
            grams
                .iter()
                .zip(grams.iter().skip(3))
                .all(|(a, b)| present(a) || present(b))
        } else {
            grams.iter().all(present)
        }
    }
}

#[derive(Default)]
pub(crate) struct Catalog {
    store: Mutex<Store>,
    pub(super) sharing: Mutex<Option<tokio_util::sync::CancellationToken>>,
    pub(super) urgent: tokio::sync::Notify,
    pub(super) writer: tokio::sync::Mutex<()>,
}

struct Entry {
    revision: u64,
    size: usize,
    record: Arc<Record>,
}

#[derive(Default)]
struct Store {
    books: HashMap<Arc<str>, Entry>,
    bytes: usize,
}

pub(super) const BUDGET: usize = 64 << 20;

impl Catalog {
    pub(super) fn get(&self, target: &Target) -> Option<Arc<Record>> {
        let store = self.store.lock().ok()?;
        let entry = store.books.get(&target.id)?;
        (entry.revision == target.revision && target.revision != 0).then(|| entry.record.clone())
    }

    pub(super) fn insert(&self, target: &Target, record: Arc<Record>) {
        let size = record.bytes() + Presence::size(&record) + size_of::<Entry>() + target.id.len();
        if !record.complete || size > BUDGET {
            return;
        }
        let mut store = self.store.lock().unwrap();
        if let Some(old) = store.books.remove(&target.id) {
            store.bytes -= old.size;
        }
        while store.bytes + size > BUDGET {
            let Some(id) = store.books.keys().next().cloned() else {
                break;
            };
            store.bytes -= store.books.remove(&id).unwrap().size;
        }
        store.bytes += size;
        store.books.insert(
            target.id.clone(),
            Entry {
                revision: target.revision,
                size,
                record,
            },
        );
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn sheet(page: usize, version: u32) -> Arc<Sheet> {
        let mut key = [0; 32];
        key[..4].copy_from_slice(&version.to_le_bytes());
        let lines = if version.is_multiple_of(7) {
            vec![]
        } else {
            vec![Line {
                text: format!("İstanbul {version} notebook notebook"),
                alternatives: vec![format!("Other reading {version}")],
                bounds: [0.1, 0.2, 0.3, 0.1],
                words: vec![],
                y: 0.2,
            }]
        };
        Arc::new(Sheet::new(page, key, lines.into()))
    }

    #[test]
    fn reused_postings_match_fresh_indexes() {
        // Deterministic random edits, including repeated edits and pages
        // whose recognized lines become empty.
        let mut seed = 13u32;
        let mut next = || {
            seed = seed.wrapping_mul(1664525).wrapping_add(1013904223);
            seed
        };
        for n in [1, 8, 15, 16, 31, 64, 113] {
            let mut old = Record::new([1; 32]);
            old.pages = (0..n).map(|i| sheet(i, next())).collect();
            old.complete = true;
            old.build();
            let saved = postcard::to_allocvec(&old).unwrap();
            for case in 0..32 {
                let mut prior: Record = postcard::from_bytes(&saved).unwrap();
                let mut current = Record::new([2; 32]);
                current.complete = true;
                current.pages = prior.pages.clone();
                let edits = match case {
                    0 => 0,
                    1 => {
                        prior.complete = false;
                        prior.postings.clear();
                        1
                    }
                    2 => {
                        current.pages.reverse();
                        0
                    }
                    3 => {
                        current.pages.push(sheet(n, next()));
                        0
                    }
                    4 => {
                        current.pages.pop();
                        0
                    }
                    5 => n,
                    _ => 1 + next() as usize % (n / 4 + 1),
                };
                for _ in 0..edits {
                    let page = next() as usize % n;
                    current.pages[page] = sheet(page, next());
                }
                let mut fresh = Record::new(current.source);
                fresh.complete = true;
                fresh.pages = current.pages.clone();
                fresh.build();
                current.build_reusing(Some(prior));
                assert_eq!(
                    postcard::to_allocvec(&current).unwrap(),
                    postcard::to_allocvec(&fresh).unwrap(),
                    "pages={n} case={case}"
                );
            }
        }
    }
}
