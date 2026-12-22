use super::{
    Catalog, Client, Document, Engine, Line, Record, Scope, Sheet, Target, Update,
    index::{BUDGET, PriorPages},
};
use anyhow::{Context, Result, ensure};
use std::{sync::Arc, time::Duration};
use tokio::{
    sync::{Mutex, mpsc, watch},
    task::spawn_blocking,
    time::{Instant, sleep_until},
};
use tokio_util::sync::CancellationToken;
use zeroize::Zeroizing;

#[cfg(target_os = "macos")]
const VERSION: &[u8] = b"vision-3\0";
#[cfg(windows)]
const VERSION: &[u8] = b"windows-ink-3\0";
#[cfg(target_os = "macos")]
const LEGACY: &[u8] = b"vision-2\0";
#[cfg(windows)]
const LEGACY: &[u8] = b"windows-ink-2\0";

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
    Missing([u8; 32], Option<Record>),
}

type Writer<'a> = tokio::sync::MutexGuard<'a, ()>;

enum RefreshStep<'a> {
    Send(Arc<Record>),
    Build([u8; 32], Writer<'a>, Option<Record>),
}

impl Lookup {
    async fn refresh_step<'a>(
        &mut self,
        catalog: &'a Catalog,
        target: &Target,
        stop: &CancellationToken,
        claimed: Option<Writer<'a>>,
    ) -> Option<RefreshStep<'a>> {
        if stop.is_cancelled() {
            return None;
        }
        let (source, prior) = match self {
            Self::Ready(book) => return Some(RefreshStep::Send(book.clone())),
            Self::Missing(source, prior) => (*source, prior.take()),
        };
        // Reuse a checkpoint only under the same writer lock as the read.
        // A different writer may have saved more pages while we were waiting.
        let (writer, prior) = if let Some(writer) = claimed {
            (writer, prior)
        } else {
            drop(prior);
            let writer = tokio::select! {
                biased;
                _ = stop.cancelled() => return None,
                writer = catalog.writer.lock() => writer,
            };
            (writer, None)
        };
        // A foreground search can finish this book while we wait. It may
        // have started before sync was enabled. Offer the same verified
        // record to this pass's exchange, releasing the writer first.
        if let Some(book) = catalog.get(target) {
            return (book.source == source).then_some(RefreshStep::Send(book));
        }
        Some(RefreshStep::Build(source, writer, prior))
    }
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
            Ok(Lookup::Missing(source, _)) => pending.push((target, Some(source))),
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
        } else if scanner.book(&catalog, &target, source, None).await.is_err() {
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
        let mut urgent = catalog.urgent.notified();
        let mut claimed = catalog.writer.try_lock().ok();
        let Ok(mut lookup) = scanner.lookup(&catalog, &target).await else {
            continue;
        };
        let retry_local = sync_only && matches!(lookup, Lookup::Missing(_, Some(_)));
        loop {
            match lookup
                .refresh_step(&catalog, &target, &stop, claimed.take())
                .await
            {
                None => break,
                Some(RefreshStep::Send(book)) => {
                    scanner.skipped |= book.skipped;
                    tokio::select! {
                        biased;
                        _ = stop.cancelled() => break,
                        _ = scanner.exchange.send(&scanner.client, &target, book) => (),
                    }
                    missed -= 1;
                    break;
                }
                Some(RefreshStep::Build(source, _writer, prior)) => tokio::select! {
                    biased;
                    _ = stop.cancelled() => break,
                    _ = urgent => urgent = catalog.urgent.notified(),
                    result = async {
                        let prior = if retry_local && prior.is_none() {
                            cached(&scanner.client, &target).await
                        } else {
                            prior
                        };
                        scanner.book(&catalog, &target, Some(source), prior).await
                    } => {
                        if result.is_ok() { missed -= 1; }
                        break;
                    }
                },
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

fn local_record(bytes: &[u8]) -> Option<Record> {
    if let Some(data) = bytes.strip_prefix(VERSION) {
        let (order, mut record): (bool, Record) = postcard::from_bytes(data).ok()?;
        record.order_v2 = order;
        return Some(record);
    }
    // A prior reader may have numbered a deleted page or sorted an index
    // differently. Its recognized lines remain useful by exact fingerprint.
    let mut record: Record = postcard::from_bytes(bytes.strip_prefix(LEGACY)?).ok()?;
    record.complete = false;
    // The current decoder can read some previously unsupported scenes,
    // including partial visibility updates, without changing their fingerprint.
    record.pages.retain(|page| !page.skipped);
    record.skipped = false;
    Some(record)
}

// Search can reopen an evicted record without going through the recognizer.
pub(super) async fn cached(client: &Client, target: &Target) -> Option<Record> {
    let bytes = Zeroizing::new(client.load_handwriting(&target.id).await?);
    let bytes_len = bytes.len();
    let decode = move || local_record(&bytes);
    if bytes_len > 256 << 10 {
        spawn_blocking(decode).await.ok()?
    } else {
        decode()
    }
}

impl Target {
    fn reader(&self, single: bool) -> Result<Option<Arc<Document>>> {
        let Some(open) = &self.open else {
            return Ok(None);
        };
        let doc = open.upgrade();
        // Find belongs to that reader. A library pass can outlive it.
        ensure!(doc.is_some() || !single, "Closed document");
        Ok(doc)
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
        let record = match cached(&self.client, target).await {
            Some(record) if record.complete && record.source == source => record,
            // A remote replacement supersedes local checkpoints. Release
            // them before waiting for the download or decoding its pages.
            Some(_) if self.exchange.available(&self.client, target, &source) => {
                return Ok(Lookup::Missing(source, None));
            }
            prior => return Ok(Lookup::Missing(source, prior)),
        };
        let book = Arc::new(record);
        catalog.insert(target, book.clone());
        Ok(Lookup::Ready(book))
    }

    async fn open(&self, target: &Target) -> Result<Option<Arc<Document>>> {
        if let Some(doc) = target.reader(self.single)? {
            if !self.single
                && !self
                    .client
                    .has_ink_files(&target.id, target.revision)
                    .await?
            {
                return Ok(None);
            }
            return Ok(Some(doc));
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
        let Ok(bytes) = postcard::to_extend(&(record.order_v2, record), VERSION.to_vec()) else {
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
        prior: Option<Record>,
    ) -> Result<()> {
        // Portable records carry page numbers from another reader. Reuse
        // lines only by matching them to this revision's visible sheets.
        let (prior, imported) = if let Some(source) = source
            && let Some(book) = self.exchange.receive(&self.client, target, source).await
        {
            ensure!(
                self.client
                    .handwriting_source(&target.id, target.revision)
                    .await?
                    == source,
                "Document changed."
            );
            (Some(book), true)
        } else {
            (prior, false)
        };
        if self.sync_only
            && prior
                .as_ref()
                .is_none_or(|book| Some(book.source) != source)
        {
            return Ok(());
        }
        let mut record = Record::new(source.unwrap_or_default());
        let previous = if let Some(doc) = self.open(target).await? {
            self.read_pages(target, &mut record, doc, source.is_some(), prior)
                .await?
        } else {
            record.complete = true;
            None
        };
        let book = spawn_blocking(move || {
            record.build_reusing(previous);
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
            // A verified import and a corrected upload count as one book.
            let before = self.exchange.transferred;
            self.exchange.send(&self.client, target, book).await;
            if imported && complete && self.exchange.transferred == before {
                self.exchange.transferred += 1;
            }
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
        prior: Option<Record>,
    ) -> Result<Option<Record>> {
        // Bound the pages being assembled, not the sum of every document
        // visited since the user opened the search panel.
        let mut remaining = BUDGET;
        if prior.is_some() {
            ensure!(
                self.client.handwriting_generation() == self.generation,
                "Index cleared."
            );
        }
        let prior = if cacheable && prior.is_none() {
            cached(&self.client, target).await
        } else {
            prior
        };
        let previous = PriorPages::new(prior.as_ref());
        let total = doc.pages.len();
        record.order_v2 = doc.ink_order_v2;
        let mut complete = doc.preview_error.is_none();
        // A partial pass must never overwrite the cached tail of a longer
        // notebook. Only replace it after visiting the last previously read page.
        let last_cached = previous.last;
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
            let sheet = if let Some(sheet) = previous.get(page, key) {
                sheet
            } else {
                ensure!(
                    !self.sync_only && !self.unavailable && self.failures < 3,
                    "Recognizer unavailable."
                );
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
        Ok(prior)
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

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn legacy_index_is_only_a_checkpoint_until_verified_against_live_pages() {
        let mut old = Record::new([1; 32]);
        old.complete = true;
        old.pages = (0..3)
            .map(|page| Arc::new(Sheet::new(page, [page as u8; 32], Arc::from([]))))
            .collect();
        let bytes = postcard::to_extend(&old, LEGACY.to_vec()).unwrap();
        let loaded = local_record(&bytes).unwrap();
        assert!(!loaded.complete);
        let prior = PriorPages::new(Some(&loaded));
        let mut current = Record::new(old.source);
        current.pages = [[1; 32], [2; 32]]
            .into_iter()
            .enumerate()
            .map(|(i, key)| prior.get(i, key).unwrap())
            .collect();
        assert!(prior.get(0, [3; 32]).is_none());
        assert_eq!(current.pages[0].page, 0);
        assert_eq!(current.pages[1].page, 1);
        assert!(Arc::ptr_eq(&current.pages[0].lines, &loaded.pages[1].lines));
        current.complete = true;
        for order in [false, true] {
            let bytes = postcard::to_extend(&(order, &current), VERSION.to_vec()).unwrap();
            let cached = local_record(&bytes).unwrap();
            assert_eq!(cached.order_v2, order);
            assert!(cached.complete);
            assert_eq!(cached.pages.len(), 2);
        }
    }

    #[test]
    fn upgrade_retries_only_previously_skipped_sheets() {
        let mut book = Record::new([4; 32]);
        let mut skipped = Sheet::new(0, [1; 32], Arc::from([]));
        skipped.skipped = true;
        let recognized = Line {
            text: "Keep this line".into(),
            alternatives: vec![],
            words: vec![],
            bounds: [0.1, 0.2, 0.3, 0.1],
            y: 0.2,
        };
        book.pages = vec![
            Arc::new(skipped),
            Arc::new(Sheet::new(1, [2; 32], Arc::from([recognized]))),
            Arc::new(Sheet::new(2, [3; 32], Arc::from([]))),
        ];
        book.complete = true;
        book.skipped = true;
        book.build();

        let bytes = postcard::to_extend(&book, LEGACY.to_vec()).unwrap();
        let loaded = local_record(&bytes).unwrap();
        let prior = PriorPages::new(Some(&loaded));
        assert!(prior.get(0, [1; 32]).is_none());
        assert_eq!(
            prior.get(0, [2; 32]).unwrap().lines[0].text,
            "Keep this line"
        );
        assert!(prior.get(2, [3; 32]).unwrap().lines.is_empty());

        // A sheet still unsupported by this reader stays skipped on later passes.
        let bytes = postcard::to_extend(&(false, &book), VERSION.to_vec()).unwrap();
        let current = local_record(&bytes).unwrap();
        assert!(current.complete && current.skipped);
        assert!(
            PriorPages::new(Some(&current))
                .get(0, [1; 32])
                .unwrap()
                .skipped
        );
    }

    #[test]
    fn closed_reader_falls_back_for_library_scans_only() {
        let target = Target {
            id: "test".into(),
            revision: 7,
            open: Some(std::sync::Weak::new()),
        };
        assert!(target.reader(false).unwrap().is_none());
        assert!(target.reader(true).is_err());
    }

    #[tokio::test]
    async fn a_checkpoint_is_reusable_only_during_the_original_writer_claim() {
        let catalog = Catalog::default();
        let target = Target {
            id: "test".into(),
            revision: 7,
            open: None,
        };
        let stop = CancellationToken::new();
        let claimed = catalog.writer.try_lock().unwrap();
        let mut lookup = Lookup::Missing([2; 32], Some(Record::new([1; 32])));
        let Some(RefreshStep::Build(_, writer, Some(prior))) = lookup
            .refresh_step(&catalog, &target, &stop, Some(claimed))
            .await
        else {
            panic!("lost the previous pages before rebuilding");
        };
        assert_eq!(prior.source, [1; 32]);
        drop(writer);
        // An interrupted build or a contended lookup must reread from disk.
        let mut contended = Lookup::Missing([2; 32], Some(prior));
        for lookup in [&mut lookup, &mut contended] {
            assert!(matches!(
                lookup.refresh_step(&catalog, &target, &stop, None).await,
                Some(RefreshStep::Build(_, _, None))
            ));
        }
    }

    #[tokio::test]
    async fn refresh_sends_a_book_finished_by_foreground_search() {
        let catalog = Catalog::default();
        let target = Target {
            id: "test".into(),
            revision: 7,
            open: None,
        };
        let stop = CancellationToken::new();
        let foreground = catalog.writer.lock().await;
        let source = [3; 32];
        let mut lookup = Lookup::Missing(source, None);
        let waiting = lookup.refresh_step(&catalog, &target, &stop, None);
        tokio::pin!(waiting);
        tokio::select! {
            biased;
            _ = &mut waiting => panic!("refresh proceeded before the foreground search finished"),
            _ = std::future::ready(()) => (),
        }
        let mut record = Record::new(source);
        record.complete = true;
        record
            .pages
            .push(Arc::new(Sheet::new(0, [4; 32], Arc::from([]))));
        let book = Arc::new(record);
        catalog.insert(&target, book.clone());
        drop(foreground);
        let Some(RefreshStep::Send(ready)) = waiting.await else {
            panic!("a foreground result must still be offered for sync");
        };
        assert!(Arc::ptr_eq(&ready, &book));
        assert!(catalog.writer.try_lock().is_ok(), "upload holds writer");

        let mut stale = Lookup::Missing([9; 32], None);
        assert!(
            stale
                .refresh_step(&catalog, &target, &stop, None)
                .await
                .is_none()
        );
        let changed = Target {
            revision: 8,
            ..target.clone()
        };
        let mut lookup = Lookup::Missing(source, None);
        assert!(matches!(
            lookup.refresh_step(&catalog, &changed, &stop, None).await,
            Some(RefreshStep::Build(_, _, _))
        ));
    }

    #[tokio::test]
    async fn canceled_refresh_does_not_wait_for_the_writer() {
        let catalog = Catalog::default();
        let target = Target {
            id: "test".into(),
            revision: 7,
            open: None,
        };
        let stop = CancellationToken::new();
        let _writer = catalog.writer.lock().await;
        let mut lookup = Lookup::Missing([3; 32], None);
        let waiting = lookup.refresh_step(&catalog, &target, &stop, None);
        tokio::pin!(waiting);
        tokio::select! {
            biased;
            _ = &mut waiting => panic!("acquired a held writer"),
            _ = std::future::ready(()) => stop.cancel(),
        }
        assert!(
            tokio::time::timeout(Duration::from_secs(1), waiting)
                .await
                .unwrap()
                .is_none()
        );
    }
}
