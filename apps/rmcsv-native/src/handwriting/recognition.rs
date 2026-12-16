use super::{
    Catalog, Client, Document, Engine, Line, Record, Scope, Sheet, Target, Update, index::BUDGET,
};
use anyhow::{Context, Result, ensure};
use std::{collections::HashMap, sync::Arc, time::Duration};
use tokio::{
    sync::{Mutex, mpsc, watch},
    task::spawn_blocking,
    time::{Instant, sleep_until},
};
use tokio_util::sync::CancellationToken;
use zeroize::Zeroizing;

#[cfg(target_os = "macos")]
const VERSION: &[u8] = b"vision-2\0";
#[cfg(windows)]
const VERSION: &[u8] = b"windows-ink-2\0";

// One system recognizer even when two windows are searching. Holding a
// weak handle here lets the last completed or cancelled scan release it.
fn engine() -> Arc<Mutex<Engine>> {
    use std::sync::Weak;
    static SHARED: std::sync::Mutex<Weak<Mutex<Engine>>> = std::sync::Mutex::new(Weak::new());
    let mut handle = SHARED.lock().unwrap();
    if let Some(engine) = handle.upgrade() {
        return engine;
    }
    let engine = Arc::new(Mutex::new(Engine::default()));
    *handle = Arc::downgrade(&engine);
    engine
}

enum Lookup {
    Ready(Arc<Record>),
    Missing([u8; 32]),
}

// Rest before the next strip so the last result can be saved immediately.
// A visibility or power change can shorten or extend a rest in progress.
struct Pacing {
    slow: watch::Receiver<bool>,
    last: Option<(Instant, Duration)>,
}

impl Pacing {
    async fn wait(&mut self) {
        let Some((finished, cost)) = self.last.take() else {
            return;
        };
        loop {
            let normal = (cost * 3).max(Duration::from_millis(300));
            let gap = if *self.slow.borrow_and_update() {
                normal * 4
            } else {
                normal
            };
            let ready = finished + gap.min(Duration::from_secs(15));
            tokio::select! {
                _ = sleep_until(ready) => return,
                Ok(()) = self.slow.changed() => {}
            }
        }
    }
}

#[derive(Default)]
pub(crate) struct Outcome {
    pub missed: usize,
    pub skipped: bool,
    pub transferred: usize,
    pub sync_failed: bool,
}

struct Scanner {
    exchange: super::sharing::Exchange,
    sync_only: bool,
    generation: u64,
    pacing: Option<Pacing>,
    client: Client,
    stop: CancellationToken,
    tx: Option<mpsc::Sender<Update>>,
    engine: Arc<Mutex<Engine>>,
    failures: usize,
    unavailable: bool,
    skipped: bool,
    single: bool,
}

pub(super) async fn scan(
    client: Client,
    catalog: Arc<Catalog>,
    scope: Scope,
    tx: mpsc::Sender<Update>,
    stop: CancellationToken,
    generation: u64,
) {
    let single = matches!(scope, Scope::Current(_));
    let targets = match scope {
        Scope::Current(book) => vec![book],
        Scope::Library(books) => books,
    };
    let mut scanner = Scanner::new(client, stop, generation);
    scanner.tx = Some(tx.clone());
    scanner.single = single;
    let total = targets.len();
    let start = Instant::now() + Duration::from_millis(160);
    let mut pending = Vec::new();
    if !single && total > 0 {
        let _ = tx.send(Update::Count(0, total)).await;
    }
    // Search everything in memory before reading the first disk index.
    // Loading a large book can evict several others from the shared cache.
    let mut cold = Vec::new();
    for target in targets {
        if let Some(book) = catalog.get(&target) {
            if tx.send(Update::Book(target, book)).await.is_err() {
                return;
            }
        } else {
            cold.push(target);
        }
    }
    for target in cold {
        match scanner.lookup(&catalog, &target).await {
            Ok(Lookup::Ready(book)) => {
                if tx.send(Update::Book(target, book)).await.is_err() {
                    return;
                }
            }
            Ok(Lookup::Missing(source)) => pending.push((target, Some(source))),
            Err(_) if single => pending.push((target, None)),
            Err(_) => {
                let _ = tx.send(Update::Partial).await;
            }
        }
    }
    if pending.is_empty() {
        return;
    }
    sleep_until(start).await;
    if pending.iter().any(|(_, source)| source.is_some()) {
        scanner.exchange.start(&scanner.client, &catalog).await;
    }
    // Existing portable results are usable even without an installed recognizer.
    if scanner.exchange.active() && pending.len() > 1 {
        pending.sort_by_cached_key(|(target, source)| {
            !source.is_some_and(|id| scanner.exchange.available(&scanner.client, target, &id))
        });
    }
    catalog.urgent.notify_waiters();
    let _writer = catalog.writer.lock().await;
    let done = total - pending.len();
    for (n, (target, source)) in pending.into_iter().enumerate() {
        if !single {
            let _ = tx.send(Update::Count(done + n, total)).await;
        }
        if let Some(book) = catalog.get(&target) {
            if tx.send(Update::Book(target, book)).await.is_err() {
                return;
            }
        } else if scanner.book(&catalog, &target, source).await.is_err() {
            let _ = tx.send(Update::Partial).await;
        }
        if scanner.failures >= 3 {
            let _ = tx
                .send(Update::Warning("Handwriting recognition stopped."))
                .await;
            break;
        }
        if scanner.stop.is_cancelled() || scanner.unavailable {
            break;
        }
    }
}

// No query or result list is created for scheduled work. A foreground miss
// interrupts the current book and gets the writer before we resume.
pub(crate) async fn refresh(
    client: Client,
    catalog: Arc<Catalog>,
    targets: Vec<Target>,
    progress: watch::Sender<usize>,
    slow: watch::Receiver<bool>,
    generation: u64,
    sync_only: bool,
) -> Outcome {
    let stop = client.cancellation();
    let _cancel = stop.clone().drop_guard();
    let mut scanner = Scanner::new(client, stop.clone(), generation);
    scanner.pacing = Some(Pacing { slow, last: None });
    scanner.sync_only = sync_only;
    scanner.exchange.start(&scanner.client, &catalog).await;
    // Turning on sync is a transfer pass. It never starts the OS recognizer.
    let mut missed = targets.len();
    for (i, target) in targets.into_iter().enumerate() {
        if stop.is_cancelled()
            || (sync_only && !scanner.exchange.active())
            || (!scanner.exchange.active() && (scanner.unavailable || scanner.failures >= 3))
        {
            break;
        }
        progress.send_replace(i + 1);
        let Ok(lookup) = scanner.lookup(&catalog, &target).await else {
            continue;
        };
        match lookup {
            Lookup::Missing(source) => loop {
                let urgent = catalog.urgent.notified();
                let _writer = catalog.writer.lock().await;
                if let Some(book) = catalog.get(&target) {
                    scanner.skipped |= book.skipped;
                    missed -= 1;
                    break;
                }
                tokio::select! {
                    biased;
                    _ = stop.cancelled() => break,
                    _ = urgent => continue,
                    result = scanner.book(&catalog, &target, Some(source)) => {
                        if result.is_ok() { missed -= 1; }
                        break;
                    }
                }
            },
            Lookup::Ready(book) => {
                scanner.skipped |= book.skipped;
                scanner.exchange.send(&scanner.client, &target, book).await;
                missed -= 1;
            }
        }
    }
    Outcome {
        missed,
        skipped: scanner.skipped,
        transferred: scanner.exchange.transferred,
        sync_failed: scanner.exchange.failed,
    }
}

// Search can reopen an evicted record without going through the recognizer.
pub(super) async fn cached(client: &Client, target: &Target) -> Option<Record> {
    let bytes = Zeroizing::new(client.load_handwriting(&target.id).await?);
    let bytes_len = bytes.len();
    let decode = move || postcard::from_bytes(bytes.strip_prefix(VERSION)?).ok();
    if bytes_len > 256 << 10 {
        spawn_blocking(decode).await.ok()?
    } else {
        decode()
    }
}

impl Scanner {
    fn new(client: Client, stop: CancellationToken, generation: u64) -> Self {
        Self {
            exchange: Default::default(),
            sync_only: false,
            generation,
            client,
            stop,
            tx: None,
            pacing: None,
            single: false,
            engine: engine(),
            failures: 0,
            unavailable: false,
            skipped: false,
        }
    }

    async fn lookup(&self, catalog: &Catalog, target: &Target) -> Result<Lookup> {
        if let Some(record) = catalog.get(target) {
            return Ok(Lookup::Ready(record));
        }
        let source = self
            .client
            .handwriting_source(&target.id, target.revision)
            .await?;
        if let Some(record) = cached(&self.client, target).await
            && record.complete
            && record.source == source
        {
            let book = Arc::new(record);
            catalog.insert(target, book.clone());
            return Ok(Lookup::Ready(book));
        }
        Ok(Lookup::Missing(source))
    }

    async fn open(&self, target: &Target) -> Result<Option<Arc<Document>>> {
        if let Some(open) = &target.open {
            return Ok(Some(open.upgrade().context("Closed document")?));
        }
        let id = target.id.clone();
        let files = self.client.ink_files(&id, target.revision).await?;
        if files.is_empty() {
            return Ok(None);
        }
        let stop = self.stop.clone();
        spawn_blocking(move || {
            Document::open_for_reading_checked(&id, files, || {
                ensure!(!stop.is_cancelled(), "Search closed");
                Ok(())
            })
            .map(|doc| Some(Arc::new(doc)))
        })
        .await?
    }

    async fn cache(&self, target: &Target, record: &Record) -> bool {
        let Ok(bytes) = postcard::to_extend(record, VERSION.to_vec()) else {
            return false;
        };
        self.client
            .save_handwriting(&target.id, bytes, self.generation)
            .await
    }

    async fn book(
        &mut self,
        catalog: &Catalog,
        target: &Target,
        source: Option<[u8; 32]>,
    ) -> Result<()> {
        if let Some(source) = source
            && let Some(book) = self.exchange.receive(&self.client, target, source).await
        {
            ensure!(
                self.client
                    .handwriting_source(&target.id, target.revision)
                    .await?
                    == source,
                "Document changed."
            );
            ensure!(self.cache(target, &book).await, "Index cleared.");
            catalog.insert(target, book.clone());
            if let Some(tx) = &self.tx {
                tx.send(Update::Book(target.clone(), book)).await?;
            }
            return Ok(());
        }
        if self.sync_only {
            return Ok(());
        }
        ensure!(
            !self.unavailable && self.failures < 3,
            "Recognizer unavailable."
        );
        let mut record = Record::new(source.unwrap_or_default());
        if let Some(doc) = self.open(target).await? {
            self.read_pages(target, &mut record, doc, source.is_some())
                .await?;
        } else {
            record.complete = true;
        }
        let book = spawn_blocking(move || {
            record.build();
            Arc::new(record)
        })
        .await?;
        let complete = book.complete;
        self.skipped |= book.skipped;
        let mut saved = source.is_none();
        if source.is_some()
            && self
                .client
                .handwriting_source(&target.id, target.revision)
                .await
                .ok()
                == source
        {
            saved = self.cache(target, &book).await;
            if saved {
                catalog.insert(target, book.clone());
            }
        }
        if let Some(tx) = &self.tx {
            tx.send(Update::Book(target.clone(), book.clone())).await?;
        }
        if saved && source.is_some() {
            self.exchange.send(&self.client, target, book).await;
        }
        if !saved && let Some(tx) = &self.tx {
            tx.send(Update::Warning(
                "Some results couldn’t be saved on this device.",
            ))
            .await?;
        }
        ensure!(saved && complete, "Incomplete recognition");
        Ok(())
    }

    async fn read_pages(
        &mut self,
        target: &Target,
        record: &mut Record,
        doc: Arc<Document>,
        cacheable: bool,
    ) -> Result<()> {
        // Bound the pages being assembled, not the sum of every document
        // visited since the user opened the search panel.
        let mut remaining = BUDGET;
        let mut previous = HashMap::new();
        if cacheable && let Some(cached) = cached(&self.client, target).await {
            previous.extend(cached.pages.into_iter().map(|sheet| (sheet.key, sheet)));
        }
        let total = doc.pages.len();
        let mut complete = doc.preview_error.is_none();
        // A partial pass must never overwrite the cached tail of a longer
        // notebook. Only replace it after visiting the last previously read page.
        let last_cached = previous
            .values()
            .map(|sheet| sheet.page)
            .max()
            .unwrap_or_default();
        let mut added = 0;
        let mut checkpoint = 1;
        let mut can_save = cacheable;
        for page in 0..total {
            let key = match doc.ink_fingerprint(page) {
                Ok(Some(key)) => key,
                Ok(None) => continue,
                Err(_) => {
                    complete = false;
                    continue;
                }
            };
            let sheet = if let Some(sheet) = previous.get(&key) {
                if page == sheet.page {
                    sheet.clone()
                } else {
                    let mut reordered = Sheet::new(page, key, sheet.lines.clone());
                    reordered.skipped = sheet.skipped;
                    Arc::new(reordered)
                }
            } else {
                if self.single
                    && let Some(tx) = &self.tx
                {
                    tx.send(Update::Count(page, total)).await?;
                }
                match self.recognize(doc.clone(), page).await {
                    Ok(Some(lines)) => {
                        added += 1;
                        Arc::new(Sheet::new(page, key, Arc::from(lines)))
                    }
                    Ok(None) => {
                        // Unsupported geometry or covered ink won't improve
                        // until the page itself or the recognizer changes.
                        let mut sheet = Sheet::new(page, key, Arc::from([]));
                        sheet.skipped = true;
                        Arc::new(sheet)
                    }
                    Err(_) => {
                        complete = false;
                        if self.unavailable || self.failures >= 3 {
                            anyhow::bail!("Recognition interrupted");
                        }
                        continue;
                    }
                }
            };
            remaining = remaining
                .checked_sub(sheet.bytes())
                .context("Document index too large")?;
            // Opening a Quick Open hit closes its search job. Checkpoint
            // the first new page before presenting it, then batch writes.
            record.pages.push(sheet.clone());
            if added >= checkpoint && page >= last_cached && page + 1 < total && can_save {
                can_save = self.cache(target, record).await;
                checkpoint = (checkpoint * 2).min(96);
                added = 0;
            }
            if total > 1
                && !sheet.lines.is_empty()
                && let Some(tx) = &self.tx
            {
                tx.send(Update::Sheet(target.clone(), sheet)).await?;
            }
        }
        record.complete = complete;
        record.skipped = record.pages.iter().any(|p| p.skipped);
        Ok(())
    }

    async fn recognize(&mut self, doc: Arc<Document>, page: usize) -> Result<Option<Vec<Line>>> {
        if let Some(pace) = &mut self.pacing {
            pace.wait().await;
        }
        let (tx, mut rx) = mpsc::channel(1);
        let stop = self.stop.clone();
        let render = spawn_blocking(move || {
            doc.visit_ink(
                page,
                || {
                    ensure!(!stop.is_cancelled(), "Search closed");
                    Ok(())
                },
                |tile| {
                    tx.blocking_send(tile)
                        .map_err(|_| anyhow::anyhow!("Search closed"))
                },
            )
        });
        let mut lines = Vec::new();
        while let Some(tile) = rx.recv().await {
            if let Some(pace) = &mut self.pacing {
                pace.wait().await;
            }
            let mut engine = self.engine.lock().await;
            let start = Instant::now();
            let recognized = engine.recognize(tile).await;
            drop(engine);
            if let Some(pace) = &mut self.pacing {
                pace.last = Some((Instant::now(), start.elapsed()));
            }
            self.failures += 1;
            #[cfg(windows)]
            if recognized
                .as_ref()
                .is_err_and(|e| e.is::<super::windows::MissingLanguage>())
            {
                if let Some(tx) = &self.tx {
                    let _ = tx
                        .send(Update::Warning(
                            "Install handwriting in Windows language settings.",
                        ))
                        .await;
                }
                self.unavailable = true;
            }
            let batch = recognized?;
            self.failures = 0;
            lines.extend(
                batch
                    .into_iter()
                    .filter(|l| !l.text.is_empty() && (0.0..=1.0).contains(&l.y)),
            );
        }
        Ok(render.await??.then_some(lines))
    }
}
