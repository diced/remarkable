//! Read and verify snapshot members, batching small encrypted objects.
use super::{CHUNK, Client, Entry, MAX_DOCUMENT, NotCached, Snapshot};
use crate::protocol::crypto::{ciphertext_len, digest};
use anyhow::{Context, Result, ensure};
use bytes::Bytes;
use futures_util::{StreamExt, TryStreamExt, stream};
use sha2::{Digest, Sha256};
use std::{
    collections::{BTreeMap, HashMap},
    sync::Arc,
};

type Members = BTreeMap<String, Vec<u8>>;
pub(super) type Downloads = HashMap<String, Bytes>;
const SMALL_OBJECT: usize = 64 << 10;

#[derive(Clone, Copy, PartialEq, Eq)]
pub(super) enum ReadMode {
    Online,
    Offline,
    Download,
    // Use local hits without filling the offline cache during a library scan.
    Transient,
}

pub(super) struct Opened {
    pub(super) bytes: Vec<u8>,
    pub(super) downloaded: Option<Bytes>,
}

// Large object reads include disk I/O, hashing and authenticated decryption.
// Keep them off the runtime threads driving the network and Screen Share.
async fn decode_object<T: Send + 'static>(
    limit: usize,
    work: impl FnOnce() -> Result<T> + Send + 'static,
) -> Result<T> {
    if limit <= SMALL_OBJECT {
        work()
    } else {
        tokio::task::spawn_blocking(work).await?
    }
}

impl Client {
    pub(super) async fn read_object(
        &self,
        kind: &'static str,
        id: &str,
        limit: usize,
        offline: bool,
    ) -> Result<Opened> {
        self.active()?;
        if self
            .inner
            .cache
            .as_ref()
            .is_some_and(|cache| cache.contains(id))
        {
            let this = self.clone();
            let id = id.to_owned();
            let hit = decode_object(limit, move || {
                let Some(bytes) = this.inner.cache.as_ref().and_then(|cache| cache.get(&id)) else {
                    return Ok(None);
                };
                ensure!(bytes.len() <= limit, "Invalid object size.");
                Ok(Some(Opened {
                    bytes: this.open_object(kind, &bytes)?,
                    downloaded: None,
                }))
            })
            .await?;
            if let Some(data) = hit {
                return Ok(data);
            }
        }
        if offline {
            return Err(NotCached.into());
        }
        let data = self.get(&format!("/objects/{id}"), limit).await?;
        let this = self.clone();
        let id = id.to_owned();
        decode_object(limit, move || {
            ensure!(
                digest(&data) == id,
                "The encrypted object failed verification."
            );
            Ok(Opened {
                bytes: this.open_object(kind, &data)?,
                downloaded: this.inner.cache.as_ref().map(|_| Bytes::from(data)),
            })
        })
        .await
    }

    pub(super) async fn save_objects(&self, objects: Downloads) {
        if objects.is_empty() || self.inner.cache.is_none() {
            return;
        }
        let this = self.clone();
        // Caching is best effort. A full disk must not block an online read.
        let _ = tokio::task::spawn_blocking(move || {
            if let Some(cache) = &this.inner.cache
                && !this.inner.stop.is_cancelled()
            {
                let _ = cache.put(&objects);
            }
        })
        .await;
    }

    pub(super) async fn read_file(&self, file: &Entry, mode: ReadMode) -> Result<Option<Vec<u8>>> {
        ensure!(
            file.size <= MAX_DOCUMENT,
            "This document is too large to open."
        );
        // Hash in manifest order, releasing each batch during a download.
        // Only a reader needs a contiguous copy of the decrypted file.
        let mut hash = Sha256::new();
        let mut received = 0;
        let mut data = (mode != ReadMode::Download).then(|| {
            if file.chunks.len() > 1 {
                Vec::with_capacity(file.size)
            } else {
                Vec::new()
            }
        });
        for batch in file.chunks.chunks(4) {
            let jobs = batch.iter().enumerate().map(|(i, id)| {
                let size = CHUNK.min(file.size - received - CHUNK * i);
                self.read_object("chunk", id, ciphertext_len(size), mode == ReadMode::Offline)
            });
            let chunks = futures_util::future::try_join_all(jobs).await?;
            let mut downloads = Downloads::new();
            for (id, chunk) in batch.iter().zip(chunks) {
                ensure!(
                    chunk.bytes.len() == CHUNK.min(file.size - received),
                    "Invalid chunk length."
                );
                hash.update(&chunk.bytes);
                received += chunk.bytes.len();
                if let Some(bytes) = chunk.downloaded {
                    downloads.insert(id.clone(), bytes);
                }
                if let Some(data) = &mut data {
                    if file.chunks.len() == 1 {
                        *data = chunk.bytes;
                    } else {
                        data.extend_from_slice(&chunk.bytes);
                    }
                }
            }
            if mode != ReadMode::Transient {
                self.save_objects(downloads).await;
            }
        }
        ensure!(
            received == file.size && hex::encode(hash.finalize()) == file.hash,
            "Document checksum failed."
        );
        Ok(data)
    }

    pub(super) async fn read_group(
        &self,
        files: Vec<Arc<Entry>>,
        mode: ReadMode,
    ) -> Result<Members> {
        let mut out = Members::new();
        let mut grouped: HashMap<&str, Vec<&Entry>> = HashMap::new();
        let mut individual = Vec::new();
        for file in &files {
            if mode != ReadMode::Offline
                && file.chunks.len() == 1
                && ciphertext_len(file.size) <= SMALL_OBJECT
            {
                grouped.entry(&file.chunks[0]).or_default().push(file);
            } else {
                individual.push(file.as_ref());
            }
        }
        let missing: Vec<_> = grouped
            .keys()
            .filter(|key| !self.inner.cache.as_ref().is_some_and(|c| c.contains(key)))
            .copied()
            .collect();
        if missing.len() > 1 {
            let total: usize = missing
                .iter()
                .map(|id| ciphertext_len(grouped[id][0].size))
                .sum();
            let path = format!("/object-batch/{}", missing.join(","));
            if let Some(body) = self.get_optional(&path, total, true).await? {
                ensure!(body.len() == total, "Incomplete encrypted batch.");
                let body = Bytes::from(body);
                let mut offset = 0;
                let mut verified = Downloads::new();
                for id in missing {
                    let rows = grouped.remove(id).context("Invalid object batch.")?;
                    let end = offset + ciphertext_len(rows[0].size);
                    let bytes = body.slice(offset..end);
                    offset = end;
                    ensure!(digest(&bytes) == id, "Invalid encrypted batch.");
                    let clear = self.open_object("chunk", &bytes)?;
                    let hash = digest(&clear);
                    for row in rows {
                        ensure!(
                            row.hash == hash && row.size == clear.len(),
                            "Document checksum failed."
                        );
                        if mode != ReadMode::Download {
                            out.insert(row.path.clone(), clear.clone());
                        }
                    }
                    verified.insert(id.to_owned(), bytes);
                }
                if mode != ReadMode::Transient {
                    self.save_objects(verified).await;
                }
            }
        }
        individual.extend(grouped.into_values().flatten());
        for entry in individual {
            if let Some(data) = self.read_file(entry, mode).await? {
                out.insert(entry.path.clone(), data);
            }
        }
        Ok(out)
    }

    pub(super) async fn read_members(
        &self,
        files: &[Arc<Entry>],
        offline: bool,
    ) -> Result<Members> {
        let mode = if offline {
            ReadMode::Offline
        } else {
            ReadMode::Online
        };
        self.read_in_mode(files, mode).await
    }

    async fn read_in_mode(&self, files: &[Arc<Entry>], mode: ReadMode) -> Result<Members> {
        let mut output = Members::new();
        let groups = files.chunks(16).map(<[_]>::to_vec);
        let mut jobs = stream::iter(groups)
            .map(|group| self.read_group(group, mode))
            .buffer_unordered(3);
        while let Some(group) = jobs.try_next().await? {
            output.extend(group);
        }
        Ok(output)
    }

    /// PDF geometry is required for annotation placement. Skip the entire
    /// document when the signed manifest has no native pen scenes.
    pub async fn ink_files(&self, id: &str, revision: u64) -> Result<Members> {
        let (snapshot, mode) = {
            let state = self.inner.session.lock().await;
            self.active()?;
            let doc = state.library.find(id).context("Notebook unavailable")?;
            ensure!(
                matches!(doc.kind.as_str(), "notebook" | "pdf")
                    && !doc.trash
                    && !doc.inherited_trash
                    && !doc.pending
                    && revision != 0
                    && doc.content_revision == revision,
                "Notebook changed"
            );
            let snapshot = state.snapshot.clone().context("No signed snapshot")?;
            let mode = if state.library.offline {
                ReadMode::Offline
            } else {
                ReadMode::Transient
            };
            (snapshot, mode)
        };
        let content = format!("{id}.content");
        let pdf = format!("{id}.pdf");
        let members = snapshot.readable_files(id, MAX_DOCUMENT)?;
        if !members
            .iter()
            .any(|entry| entry.path.ends_with(".rm") && entry.size > 0)
        {
            return Ok(Members::new());
        }
        let files: Vec<_> = members
            .iter()
            .filter(|entry| {
                entry.path == content || entry.path.ends_with(".rm") || entry.path == pdf
            })
            .cloned()
            .collect();
        let members = self.read_in_mode(&files, mode).await?;
        self.active()?;
        Ok(members)
    }

    pub(in crate::protocol) async fn document_files(
        &self,
        snapshot: &Snapshot,
        id: &str,
        offline: bool,
        max_bytes: usize,
    ) -> Result<Members> {
        let files = snapshot.readable_files(id, max_bytes)?;
        self.read_members(files, offline).await
    }
}
