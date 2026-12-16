//! Search signed documents locally. Only changed handwriting needs recognition.
#[cfg(target_os = "macos")]
mod macos;
#[cfg(target_os = "macos")]
use macos::Engine;
#[cfg(target_os = "macos")]
pub(crate) use macos::worker;
#[cfg(windows)]
mod windows;
#[cfg(windows)]
use windows::Engine;

mod index;
pub(crate) use index::Catalog;
use index::{Record, Sheet};
mod matching;
mod recognition;
mod sharing;
use crate::{documents::Document, protocol::Client};
pub(crate) use matching::Excerpt;
use matching::Query;
pub(crate) use recognition::refresh;
use serde::{Deserialize, Serialize};
use std::{
    sync::{Arc, Weak},
    time::Duration,
};
use tokio::{
    runtime::Handle,
    sync::{mpsc, watch},
    time::Instant,
};
use tokio_util::task::AbortOnDropHandle;

#[derive(Serialize, Deserialize)]
struct Word {
    start: usize,
    end: usize,
    bounds: [f32; 4],
}

#[derive(Serialize, Deserialize)]
struct Line {
    bounds: [f32; 4],
    words: Vec<Word>,
    text: String,
    alternatives: Vec<String>,
    y: f32,
}

#[derive(Clone)]
pub(crate) struct Target {
    pub id: Arc<str>,
    pub revision: u64,
    pub open: Option<Weak<Document>>,
}

impl From<&crate::protocol::Document> for Target {
    fn from(doc: &crate::protocol::Document) -> Self {
        Self {
            id: doc.id.as_str().into(),
            revision: doc.content_revision,
            open: None,
        }
    }
}

pub(crate) fn searchable(doc: &crate::protocol::Document) -> bool {
    matches!(doc.kind.as_str(), "notebook" | "pdf")
        && !doc.trash
        && !doc.inherited_trash
        && !doc.pending
        && doc.content_revision != 0
}

pub(crate) enum Scope {
    Current(Target),
    Library(Vec<Target>),
}

pub(crate) struct Hit {
    pub book: Arc<str>,
    pub revision: u64,
    pub page: usize,
    pub excerpt: Excerpt,
    pub y: f32,
    pub approximate: bool,
    pub boxes: Vec<[f32; 4]>,
}

#[derive(Default, Clone)]
pub(crate) struct Progress {
    pub query: String,
    // Progress-only messages share the previous results with the UI.
    pub hits: Arc<Vec<Arc<Hit>>>,
    pub scanned: usize,
    pub total: usize,
    pub partial: bool,
    pub warning: Option<&'static str>,
    pub limited: bool,
    pub done: bool,
}

enum Update {
    Book(Target, Arc<Record>),
    Sheet(Target, Arc<Sheet>),
    Count(usize, usize),
    Partial,
    Warning(&'static str),
}

pub(crate) struct Job {
    query: watch::Sender<String>,
    _task: AbortOnDropHandle<()>,
}

impl Job {
    pub fn start(
        client: Client,
        catalog: Arc<Catalog>,
        scope: Scope,
        query: String,
        runtime: &Handle,
    ) -> (Self, watch::Receiver<Progress>) {
        let generation = client.handwriting_generation();
        let (query, input) = watch::channel(query);
        let (results, rx) = watch::channel(Progress::default());
        let task = runtime.spawn(async move {
            let stop = client.cancellation();
            let _guard = stop.clone().drop_guard();
            let single = matches!(scope, Scope::Current(_));
            // Backpressure keeps at most one full document queued.
            let (tx, pages) = mpsc::channel(1);
            let work = async {
                tokio::join!(
                    recognition::scan(client.clone(), catalog, scope, tx, stop.clone(), generation),
                    follow(client, input, pages, results, single)
                );
            };
            tokio::select! {
                _ = stop.cancelled() => (),
                _ = work => (),
            }
        });
        (
            Self {
                query,
                _task: AbortOnDropHandle::new(task),
            },
            rx,
        )
    }

    pub fn search(&self, query: String) {
        self.query.send_replace(query);
    }
}

impl Progress {
    fn append(&mut self, target: &Target, sheet: &Sheet, query: &Query, limit: usize) {
        if !self.limited
            && let Some(hit) = query.find(target, sheet)
        {
            if self.hits.len() == limit {
                self.limited = true;
            } else {
                Arc::make_mut(&mut self.hits).push(Arc::new(hit));
            }
        }
    }

    fn search(
        &mut self,
        target: &Target,
        book: &Record,
        query: &Query,
        limit: usize,
        input: &watch::Receiver<String>,
    ) {
        if self.limited {
            return;
        }
        for (i, page) in book.candidates(query).enumerate() {
            if self.limited || (i.is_multiple_of(32) && input.has_changed().unwrap_or(true)) {
                break;
            }
            self.append(target, &book.pages[page], query, limit);
        }
    }
}

// A document search pins just its open book. A library search follows
// the shared RAM cache and reopens only plausible matches from disk.
enum SearchBook {
    Open(Arc<Record>),
    Indexed {
        record: Weak<Record>,
        source: [u8; 32],
        terms: index::Presence,
    },
}

impl SearchBook {
    async fn search(
        &self,
        client: &Client,
        target: &Target,
        query: &Query,
        state: &mut Progress,
        limit: usize,
        input: &watch::Receiver<String>,
    ) {
        let mut search = |book: &Record| state.search(target, book, query, limit, input);
        match self {
            Self::Open(book) => search(book),
            Self::Indexed {
                record,
                source,
                terms,
            } if terms.may_match(query) => {
                if let Some(book) = record.upgrade() {
                    search(&book);
                } else {
                    // A sync may have changed the saved index while the panel was open.
                    match recognition::cached(client, target).await {
                        Some(book) if book.complete && book.source == *source => search(&book),
                        _ => state.partial = true,
                    }
                }
            }
            Self::Indexed { .. } => {}
        }
    }
}

async fn follow(
    client: Client,
    mut input: watch::Receiver<String>,
    mut pages: mpsc::Receiver<Update>,
    results: watch::Sender<Progress>,
    single: bool,
) {
    let limit = if single { usize::MAX } else { 200 };
    let mut state = Progress {
        query: input.borrow_and_update().clone(),
        ..Default::default()
    };
    let mut query = Query::new(&state.query);
    let mut books: Vec<(Target, SearchBook)> = Vec::new();
    let mut filter_budget = 8 << 20;
    // New pages arrive as soon as they are recognized. Retire their individual
    // entries when the corresponding book's posting lists are ready.
    let mut partial: Vec<(Target, Arc<Sheet>)> = Vec::new();
    let mut publish = Instant::now();
    let mut dirty = false;
    loop {
        tokio::select! {
            changed = input.changed() => {
                if changed.is_err() { return; }
                tokio::time::sleep(Duration::from_millis(22)).await;
                state.query = input.borrow_and_update().clone();
                query = Query::new(&state.query);
                state.hits = Arc::default();
                state.limited = false;
                for (n, (target, book)) in books.iter().enumerate() {
                    if n % 32 == 0 {
                        tokio::task::yield_now().await;
                    }
                    if input.has_changed().unwrap_or(true) || state.limited { break; }
                    book.search(&client, target, &query, &mut state, limit, &input).await;
                }
                for (target, sheet) in &partial {
                    if state.limited || input.has_changed().unwrap_or(true) { break; }
                    state.append(target, sheet, &query, limit);
                }
                publish = Instant::now();
            }
            _ = tokio::time::sleep_until(publish), if dirty => (),
            update = pages.recv(), if !state.done => match update {
                Some(Update::Sheet(target, sheet)) => {
                    state.append(&target, &sheet, &query, limit);
                    partial.push((target, sheet));
                }
                Some(Update::Book(target, book)) => {
                    if !single {
                        state.scanned += 1;
                    }
                    if book.skipped {
                        state.warning.get_or_insert("Some pages don’t support handwriting search.");
                    }
                    if partial.last().is_some_and(|(t, _)| t.id == target.id) {
                        partial.retain(|(t, _)| t.id != target.id);
                    } else {
                        state.search(&target, &book, &query, limit, &input);
                    }
                    if !book.pages.is_empty() {
                        let entry = if single {
                            SearchBook::Open(book)
                        } else {
                            SearchBook::Indexed {
                                record: Arc::downgrade(&book),
                                source: book.source,
                                terms: index::Presence::new(&book, &mut filter_budget),
                            }
                        };
                        books.push((target, entry));
                    }
                }
                Some(Update::Count(n, total)) => {
                    state.scanned = n;
                    state.total = total;
                }
                Some(Update::Partial) => {
                    // A failed book may never deliver its final Record.
                    partial.clear();
                    state.partial = true;
                }
                Some(Update::Warning(message)) => {
                    state.partial = true;
                    state.warning = Some(message);
                }
                None => state.done = true,
            }
        }
        dirty = !input.has_changed().unwrap_or(true);
        if dirty && (state.done || Instant::now() >= publish) {
            results.send_replace(state.clone());
            publish = Instant::now() + Duration::from_millis(110);
            dirty = false;
        }
    }
}
