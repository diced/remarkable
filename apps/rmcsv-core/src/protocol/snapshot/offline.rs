//! Inspect the encrypted cache and keep complete books available offline.
use super::{
    CHUNK, Client, Entry, MAX_DOCUMENT, Snapshot,
    read::{Downloads, ReadMode},
};
use crate::protocol::{
    Cache,
    cache::{BUDGET, Inventory},
    crypto::ciphertext_len,
};
use anyhow::{Context, Result, ensure};
use futures_util::{StreamExt, TryStreamExt, stream};
use std::{
    collections::HashSet,
    sync::Arc,
    time::{Duration, Instant},
};
use zeroize::Zeroizing;

const DOWNLOAD_FAILED: &str =
    "Couldn’t keep this file offline. Check available storage and refresh.";

#[derive(serde::Serialize)]
pub struct OfflineFiles {
    pub revision: u64,
    pub bytes: u64,
    pub budget: u64,
    pub documents: Vec<String>,
}

pub(super) enum PinStatus {
    Unchecked,
    Complete,
    RetryAt(Instant),
}

impl Snapshot {
    fn local(&self, id: &str, inventory: &Inventory) -> bool {
        self.readable_files(id, MAX_DOCUMENT).is_ok_and(|files| {
            files
                .iter()
                .all(|f| f.chunks.iter().all(|key| inventory.contains(key)))
        })
    }

    pub(super) fn missing_pins(&self, cache: &Cache) -> HashSet<&str> {
        let inventory = cache.inventory();
        self.pins
            .iter()
            .map(String::as_str)
            .filter(|id| !inventory.contains(id))
            .collect()
    }

    pub(super) fn missing_metadata(&self, missing: &HashSet<&str>) -> Vec<Arc<Entry>> {
        if missing.is_empty() {
            return Vec::new();
        }
        self.members
            .values()
            .flatten()
            .filter(|file| {
                &file.path[36..] == ".metadata"
                    && file.chunks.iter().any(|id| missing.contains(id.as_str()))
            })
            .cloned()
            .collect()
    }
}

impl Client {
    // A full disk can leave the signed catalog readable in memory but missing
    // an object needed at next launch. Pinned objects can't be evicted, so a
    // complete catalog needs only one index check for its entire lifetime.
    pub(in crate::protocol) async fn repair_pins(
        &self,
        snapshot: &Snapshot,
        explicit: bool,
    ) -> Result<()> {
        let Some(cache) = &self.inner.cache else {
            return Ok(());
        };
        let mut status = snapshot.pin_status.lock().await;
        match *status {
            PinStatus::Complete if !explicit => return Ok(()),
            PinStatus::RetryAt(time) if !explicit && Instant::now() < time => return Ok(()),
            _ => {}
        }
        let mut missing = snapshot.missing_pins(cache);
        if !missing.is_empty() {
            // Back off if storage stays full. An explicit download always retries.
            *status = PinStatus::RetryAt(Instant::now() + Duration::from_secs(300));
            let manifest = &snapshot.head.manifest;
            if missing.remove(manifest.as_str()) {
                let opened = self
                    .read_object("manifest", manifest, ciphertext_len(16 * CHUNK), false)
                    .await?;
                drop(Zeroizing::new(opened.bytes));
                if let Some(bytes) = opened.downloaded {
                    self.save_objects(Downloads::from([(manifest.clone(), bytes)]))
                        .await;
                }
                ensure!(cache.contains(manifest), DOWNLOAD_FAILED);
            }
            for group in snapshot.missing_metadata(&missing).chunks(16) {
                self.read_group(group.to_vec(), ReadMode::Download).await?;
                let inventory = cache.inventory();
                ensure!(
                    group
                        .iter()
                        .all(|file| file.chunks.iter().all(|id| inventory.contains(id))),
                    DOWNLOAD_FAILED
                );
            }
        }
        *status = PinStatus::Complete;
        Ok(())
    }

    /// Coalesced invalidation after cache commits, including writes that
    /// finish after the initiating window closes.
    pub fn cache_changes(&self) -> Option<tokio::sync::watch::Receiver<()>> {
        self.inner.cache.as_ref().map(Cache::subscribe)
    }

    /// The list is derived from the signed manifest and the cache index. It
    /// is a hint only: normal open still authenticates and hashes each file.
    pub async fn offline_files(&self) -> Result<OfflineFiles> {
        let state = self.inner.session.lock().await;
        self.active()?;
        let snapshot = state.snapshot.clone().context("Open the library first.")?;
        drop(state);
        let cache = self
            .inner
            .cache
            .as_ref()
            .context("Sign in with Keep me signed in to download files.")?;
        let inventory = cache.inventory();
        let files = tokio::task::spawn_blocking(move || {
            let mut documents = Vec::new();
            if snapshot.pins.iter().all(|pin| inventory.contains(pin)) {
                for doc in snapshot.docs.values() {
                    if doc.kind != "folder" && snapshot.local(&doc.id, &inventory) {
                        documents.push(doc.id.clone());
                    }
                }
            }
            OfflineFiles {
                revision: snapshot.head.sequence,
                bytes: inventory.bytes,
                budget: BUDGET,
                documents,
            }
        })
        .await?;
        self.active()?;
        Ok(files)
    }

    /// Verify and cache one book without creating a renderer or retaining the
    /// entire decrypted notebook. A cache write failure is visible here even
    /// though online reads can normally proceed with a full cache.
    pub async fn download(&self, id: &str, revision: u64) -> Result<()> {
        let state = self.inner.session.lock().await;
        self.active()?;
        let cache = self
            .inner
            .cache
            .as_ref()
            .context("Sign in with Keep me signed in to download files.")?;
        let snapshot = state.snapshot.clone().context("Open the library first.")?;
        ensure!(!state.library.offline, "Connect before downloading files.");
        ensure!(
            snapshot.head.sequence == revision,
            "Refresh the library and try again."
        );
        let content_revision = state
            .library
            .find(id)
            .filter(|doc| {
                doc.kind != "folder"
                    && !doc.trash
                    && !doc.inherited_trash
                    && doc.content_revision != 0
            })
            .context("Choose a synced document.")?
            .content_revision;
        drop(state);
        let files = snapshot.readable_files(id, MAX_DOCUMENT)?;
        self.repair_pins(&snapshot, true).await?;
        let groups = files.chunks(16).map(<[_]>::to_vec);
        let mut jobs = stream::iter(groups)
            .map(|group| self.read_group(group, ReadMode::Download))
            .buffer_unordered(2);
        while jobs.try_next().await?.is_some() {
            self.active()?;
        }
        let state = self.inner.session.lock().await;
        self.active()?;
        let current = state.snapshot.as_ref().context("Open the library first.")?;
        ensure!(
            state.library.find(id).is_some_and(|doc| !doc.trash
                && !doc.inherited_trash
                && doc.content_revision == content_revision),
            "The document changed during download. Download it again."
        );
        let inventory = cache.inventory();
        ensure!(
            current.local(id, &inventory) && current.pins.iter().all(|pin| inventory.contains(pin)),
            DOWNLOAD_FAILED
        );
        Ok(())
    }
}
