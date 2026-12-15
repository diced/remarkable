//! Settings reads the verified manifest and the local database, never the
//! contents of a notebook. Only locally reproducible data can be cleared.
use super::super::{Client, SnapshotUsage};
use super::{BUDGET, CACHE, Cache, OBJECTS, SIZES};
use anyhow::{Context, Result};

#[derive(Clone, Copy)]
pub struct StorageUsage {
    pub server: Option<SnapshotUsage>,
    pub database_bytes: Option<u64>,
    pub cached_bytes: u64,
    pub cache_limit: u64,
    pub removable_bytes: u64,
    pub index_bytes: u64,
    pub index_records: u64,
}

#[derive(Clone, Copy, PartialEq)]
pub enum LocalData {
    OfflineFiles,
    Handwriting,
}

impl Client {
    pub async fn storage_usage(&self) -> Result<StorageUsage> {
        self.active()?;
        let server = self
            .inner
            .session
            .lock()
            .await
            .snapshot
            .as_ref()
            .map(|s| s.usage);
        let client = self.clone();
        tokio::task::spawn_blocking(move || {
            let (index_bytes, index_records) = client.handwriting_usage()?;
            let mut usage = StorageUsage {
                server,
                index_bytes,
                index_records,
                database_bytes: None,
                cached_bytes: 0,
                cache_limit: BUDGET,
                removable_bytes: 0,
            };
            if let Some(cache) = &client.inner.cache {
                usage.database_bytes = Some(client.inner.dir.join(CACHE).metadata()?.len());
                let index = cache.index.lock().unwrap();
                usage.cached_bytes = index.inventory.bytes;
                let pinned: u64 = index
                    .pinned
                    .iter()
                    .filter_map(|id| index.sizes.get(id.as_str()).map(|&(size, _)| size))
                    .sum();
                usage.removable_bytes = usage.cached_bytes.saturating_sub(pinned);
            }
            client.active()?;
            Ok(usage)
        })
        .await?
    }

    pub async fn clear_local(&self, data: LocalData) -> Result<()> {
        let client = self.clone();
        // A refresh can change the set of metadata needed for offline sign-in.
        let _updates = match data {
            LocalData::OfflineFiles => Some(self.inner.updates.lock().await),
            LocalData::Handwriting => None,
        };
        tokio::task::spawn_blocking(move || {
            client.active()?;
            match data {
                LocalData::Handwriting => client.clear_handwriting(),
                LocalData::OfflineFiles => client
                    .inner
                    .cache
                    .as_ref()
                    .context("No saved library on this device.")?
                    .clear_unpinned(),
            }
        })
        .await?
    }
}

impl Cache {
    fn clear_unpinned(&self) -> Result<()> {
        let _writer = self.writer.lock().unwrap();
        let keys: Vec<_> = {
            let index = self.index.lock().unwrap();
            anyhow::ensure!(
                !index.pinned.is_empty(),
                "Open the library before clearing files."
            );
            index
                .sizes
                .keys()
                .filter(|id| !index.pinned.contains(id.as_ref()))
                .cloned()
                .collect()
        };
        if keys.is_empty() {
            return Ok(());
        }
        let tx = self.db.begin_write()?;
        {
            let mut objects = tx.open_table(OBJECTS)?;
            let mut sizes = tx.open_table(SIZES)?;
            for id in &keys {
                objects.remove(id.as_ref())?;
                sizes.remove(id.as_ref())?;
            }
        }
        tx.commit()?;
        let mut index = self.index.lock().unwrap();
        for id in keys {
            index.remove(&id);
        }
        drop(index);
        self.changes.send_replace(());
        Ok(())
    }
}
