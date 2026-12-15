//! Reader-side rmcsv v2 protocol. Only the tablet can publish a signed head.
mod auth;
mod cache;
mod changes;
mod crypto;
mod desktop;
pub use desktop::{ServerUsage, Totals};
mod ink_sync;
pub use ink_sync::{InkInventory, InkSlot};
mod projection;
mod snapshot;
mod transport;
mod upload;

pub use upload::{MAX_UPLOAD, preflight_upload};

use anyhow::{Context, Result, ensure};
use auth::Reader;
use cache::Cache;
pub use cache::{LocalData, StorageUsage};
use changes::Pending;
pub use changes::{Change, UnconfirmedChange};
use crypto::Access;
use snapshot::Snapshot;
pub use snapshot::{NotCached, OfflineFiles, SnapshotUsage};
use std::{collections::BTreeMap, path::PathBuf, sync::Arc};
use tokio::sync::Mutex;
use tokio_util::sync::CancellationToken;

const DRAFT_LIMIT: &str = "Choose up to 256 MiB of source files per draft.";

#[derive(Clone, Debug, Default)]
pub struct Library {
    pub docs: Arc<[Document]>,
    pub issues: Arc<[Issue]>,
    pub revision: u64,
    pub pending_count: usize,
    pub writable: bool,
    pub offline: bool,
}

impl Library {
    /// Count proposals, not rows. Several proposals may affect one item.
    pub fn remaining_changes(&self) -> usize {
        changes::MAX_CHANGES.saturating_sub(self.pending_count)
    }

    // Each projection has its own immutable row set. An unchanged poll shares
    // it. Pending changes can replace it without advancing the signed head.
    pub fn same_view(&self, other: &Self) -> bool {
        self.revision == other.revision && Arc::ptr_eq(&self.docs, &other.docs)
    }

    pub fn find(&self, id: &str) -> Option<&Document> {
        let i = self
            .docs
            .binary_search_by(|doc| doc.id.as_str().cmp(id))
            .ok()?;
        self.docs.get(i)
    }
}

#[derive(Debug, Clone, Default, PartialEq, Eq, serde::Serialize)]
pub struct Document {
    pub id: String,
    pub title: String,
    pub parent: String,
    pub folder: String,
    pub kind: String,
    // Last signed revision that changed this book's files. Pending uploads
    // start at zero and become reloadable as soon as the tablet signs them.
    pub content_revision: u64,
    // A native archive also carries the signed metadata, even after a rename
    // or move that left every page untouched. Keep this local to the reader.
    #[serde(skip)]
    pub metadata_revision: u64,
    pub modified: Option<i64>,
    pub last_opened_page: Option<usize>,
    pub pinned: bool,
    pub trash: bool,
    pub inherited_trash: bool,
    pub pending: bool,
}

#[derive(Clone, Debug, serde::Serialize)]
pub struct Issue {
    pub id: String,
    pub name: String,
    pub message: String,
    pub dismissible: bool,
    pub original: Option<String>,
}

struct Session {
    reader: Reader,
    snapshot: Option<Arc<Snapshot>>,
    pending: Vec<Pending>,
    cursor: Option<String>,
    // Reopen a just-imported document while waiting for tablet sync. Retain
    // only one encrypted body, shared with the PUT and never written to disk.
    latest_upload: Option<(String, bytes::Bytes)>,
    library: Library,
}

struct Inner {
    http: reqwest::Client,
    listener: tokio::sync::OnceCell<reqwest::Client>,
    access: Access,
    username: String,
    server: String,
    dir: PathBuf,
    cache: Option<Cache>,
    handwriting: std::sync::Mutex<cache::Handwriting>,
    // Polls and edits are serialized. Keep the session available to concurrent
    // document windows while waiting for the relay.
    updates: Mutex<()>,
    session: Mutex<Session>,
    stop: CancellationToken,
}

#[derive(Clone)]
pub struct Client {
    inner: Arc<Inner>,
}

impl Client {
    async fn new(
        http: reqwest::Client,
        dir: PathBuf,
        reader: Reader,
        access: Access,
        remember: bool,
    ) -> Result<Self> {
        let (dir, cache) = tokio::task::spawn_blocking(move || -> Result<_> {
            cache::private_directory(&dir)?;
            let cache = remember.then(|| Cache::new(&dir)).transpose()?;
            Ok((dir, cache))
        })
        .await??;
        Ok(Self {
            inner: Arc::new(Inner {
                http,
                listener: Default::default(),
                dir,
                cache,
                handwriting: Default::default(),
                username: reader.username.clone(),
                server: reader.server.clone(),
                access,
                updates: Mutex::new(()),
                session: Mutex::new(Session {
                    reader,
                    snapshot: None,
                    pending: vec![],
                    cursor: None,
                    latest_upload: None,
                    library: Library::default(),
                }),
                stop: CancellationToken::new(),
            }),
        })
    }

    pub fn server(&self) -> &str {
        &self.inner.server
    }
    pub fn username(&self) -> &str {
        &self.inner.username
    }
    pub fn vault_id(&self) -> &str {
        &self.inner.access.first.vault
    }
    pub fn vault_url(&self) -> String {
        format!("{}/v2/vaults/{}", self.server(), self.vault_id())
    }
    pub fn http(&self) -> &reqwest::Client {
        &self.inner.http
    }
    pub fn read_token(&self) -> &str {
        &self.inner.access.token
    }
    pub fn cancellation(&self) -> CancellationToken {
        self.inner.stop.child_token()
    }
    pub fn epoch(&self) -> u64 {
        self.inner.access.epoch
    }
    fn key(&self) -> &[u8; 32] {
        &self.inner.access.key
    }

    fn active(&self) -> Result<()> {
        ensure!(!self.inner.stop.is_cancelled(), "Signed out.");
        Ok(())
    }

    /// End only this process's requests, leaving the device login intact.
    pub fn close_session(&self) {
        self.inner.stop.cancel();
    }

    pub async fn sign_out(&self) -> Result<()> {
        self.close_session();
        let _update = self.inner.updates.lock().await;
        self.inner.session.lock().await.latest_upload = None;
        Self::forget(self.inner.dir.clone()).await
    }

    pub async fn forget(state_dir: PathBuf) -> Result<()> {
        tokio::task::spawn_blocking(move || cache::forget(&state_dir)).await?
    }

    async fn cached(&self, state: &mut Session) -> Result<Option<Library>> {
        if state.snapshot.is_none() {
            if self.inner.cache.is_none() {
                return Ok(None);
            }
            let snapshot = self
                .load_snapshot(&state.reader.checkpoint, true, None)
                .await;
            let snapshot = match snapshot {
                Err(err) if err.is::<snapshot::NotCached>() => return Ok(None),
                other => other?,
            };
            state.library = snapshot.project(&[], false)?;
            if let Some(cache) = &self.inner.cache {
                cache.pin(snapshot.pins.clone());
            }
            state.snapshot = Some(Arc::new(snapshot));
        }
        state.library.offline = true;
        state.library.writable = false;
        Ok(Some(state.library.clone()))
    }

    pub async fn cached_library(&self) -> Result<Option<Library>> {
        let _update = self.inner.updates.lock().await;
        let mut state = self.inner.session.lock().await;
        self.active()?;
        if state.snapshot.is_some() {
            return Ok(Some(state.library.clone()));
        }
        self.cached(&mut state).await
    }

    pub async fn refresh(&self) -> Result<Library> {
        let _update = self.inner.updates.lock().await;
        self.active()?;
        match self.refresh_online().await {
            Ok(library) => Ok(library),
            Err(err) => {
                // A stale or divergent head is a hold. Leave the verified
                // snapshot readable, but require a fresh tip before edits.
                let mut state = self.inner.session.lock().await;
                state.library.writable = false;
                if err.is::<transport::Offline>() {
                    return self.cached(&mut state).await?.ok_or(err);
                }
                Err(err)
            }
        }
    }

    async fn refresh_online(&self) -> Result<Library> {
        let (previous, last, known) = {
            let state = self.inner.session.lock().await;
            (
                state.reader.checkpoint.clone(),
                state.snapshot.clone(),
                state.pending.clone(),
            )
        };
        let desktop::State {
            head: tip,
            proposals,
            cursor,
        } = self.desktop_state().await?;
        self.prove_lineage(
            &tip,
            previous.sequence,
            &previous.verified_id(self.vault_id())?,
        )
        .await?;
        let pending = self.pending(proposals, &known).await?;
        let advanced = previous.signature != tip.signature;
        self.active()?;
        if !advanced && let Some(snapshot) = &last {
            // A failed cache write must not turn an online read into a hold.
            let _ = self.repair_pins(snapshot, false).await;
            self.active()?;
        }
        if !advanced && last.is_some() && known == pending {
            let mut state = self.inner.session.lock().await;
            state.cursor = Some(cursor);
            state.library.writable = true;
            state.library.offline = false;
            return Ok(state.library.clone());
        }
        let snapshot = match last {
            Some(snapshot) if !advanced => snapshot,
            _ => Arc::new(self.load_snapshot(&tip, false, last.as_deref()).await?),
        };
        let library = snapshot.project(&pending, true)?;
        let mut state = self.inner.session.lock().await;
        self.active()?;
        if advanced {
            let old = std::mem::replace(&mut state.reader.checkpoint, tip);
            if self.inner.cache.is_some()
                && let Err(error) = cache::save_reader(&self.inner.dir, &state.reader)
            {
                state.reader.checkpoint = old;
                return Err(error.context("Could not save the verified checkpoint."));
            }
        }
        // Keep protecting the previous offline catalog until validation and
        // the durable checkpoint update have both succeeded.
        if let Some(cache) = &self.inner.cache {
            cache.pin(snapshot.pins.clone());
        }
        state.snapshot = Some(snapshot);
        state.latest_upload = state
            .latest_upload
            .take()
            .filter(|(id, _)| pending.iter().any(|p| p.id == *id));
        state.pending = pending;
        state.cursor = Some(cursor);
        state.library = library.clone();
        Ok(library)
    }

    pub async fn open(&self, id: &str) -> Result<(Document, BTreeMap<String, Vec<u8>>)> {
        self.open_with_limit(id, usize::MAX).await
    }

    /// Bound the total member bytes before loading another book into a draft.
    pub async fn open_with_limit(
        &self,
        id: &str,
        max_bytes: usize,
    ) -> Result<(Document, BTreeMap<String, Vec<u8>>)> {
        let (_, doc, files) = self.open_versioned(id, max_bytes).await?;
        Ok((doc, files))
    }

    /// Capture the signed head alongside the members, before any network
    /// work. A newer catalog may have arrived by the time the book renders.
    pub async fn open_versioned(
        &self,
        id: &str,
        max_bytes: usize,
    ) -> Result<(u64, Document, BTreeMap<String, Vec<u8>>)> {
        let state = self.inner.session.lock().await;
        self.active()?;
        let doc = state
            .library
            .find(id)
            .filter(|doc| doc.kind != "folder")
            .context("This document is no longer available.")?
            .clone();
        let snapshot = state.snapshot.clone().context("Open a library first.")?;
        let pending = state
            .pending
            .iter()
            .find(|p| p.upload_id().as_deref() == Some(id))
            .cloned();
        let offline = state.library.offline;
        drop(state);
        let files = if snapshot.contains(id) {
            self.document_files(&snapshot, id, offline, max_bytes)
                .await?
        } else {
            let item = pending.context("Pending upload no longer available.")?;
            let files = self.pending_files(&doc, &item, max_bytes).await?;
            ensure!(
                files.values().map(Vec::len).sum::<usize>() <= max_bytes,
                DRAFT_LIMIT
            );
            files
        };
        self.active()?;
        Ok((snapshot.head.sequence, doc, files))
    }
}
