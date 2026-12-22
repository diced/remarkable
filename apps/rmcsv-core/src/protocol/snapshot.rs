//! Index the signed manifest, then fetch only new or changed descriptors.
mod offline;
mod read;

pub use offline::OfflineFiles;
use offline::PinStatus;
use read::Downloads;

use super::{
    Client, Document,
    crypto::{Head, ciphertext_len, valid_id},
    transport::decode,
};
use anyhow::{Context, Result, ensure};
use serde::Deserialize;
use serde_json::Value;
use sha2::{Digest, Sha256};
use std::{
    collections::{BTreeMap, HashMap, HashSet},
    fmt,
    sync::Arc,
};
use tokio::sync::Mutex;
use zeroize::Zeroizing;

const CHUNK: usize = 1 << 20;
const MAX_DOCUMENT: usize = 256 << 20;

#[derive(Debug)]
pub struct NotCached;
impl fmt::Display for NotCached {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(
            f,
            "Reconnect to open this document. Some files are not cached on this device."
        )
    }
}
impl std::error::Error for NotCached {}

#[derive(Deserialize)]
struct Manifest {
    version: u8,
    epoch: u64,
    entries: Vec<Entry>,
}

#[derive(Deserialize, PartialEq, Eq)]
struct Entry {
    path: String,
    #[serde(default)]
    dir: bool,
    #[serde(default)]
    size: usize,
    #[serde(default)]
    chunks: Vec<String>,
    #[serde(default)]
    hash: String,
}

impl Manifest {
    // Charge each ciphertext object to its first path in signed manifest order.
    // Borrow chunk IDs here, before filtering out tablet-only files.
    fn validate_and_measure(&self, epoch: u64, manifest_id: &str) -> Result<Vec<u64>> {
        ensure!(
            self.version == 2 && self.epoch == epoch && self.entries.len() <= 200_000,
            "Unsupported snapshot or encryption period."
        );
        let mut seen = HashSet::from([manifest_id]);
        let mut sizes = Vec::with_capacity(self.entries.len());
        let mut folders = HashSet::new();
        let mut previous = "";
        for entry in &self.entries {
            let path = entry.path.as_str();
            ensure!(
                path > previous
                    && path.len() <= 4096
                    && !path.contains(['\\', '\0'])
                    && !path.split('/').any(|part| matches!(part, "" | "." | "..")),
                "Invalid or duplicate snapshot path."
            );
            if let Some((parent, _)) = path.rsplit_once('/') {
                ensure!(folders.contains(parent), "Missing snapshot directory.");
            }
            previous = path;
            let mut bytes = 0;
            if entry.dir {
                ensure!(
                    entry.size == 0 && entry.hash.is_empty() && entry.chunks.is_empty(),
                    "Invalid snapshot folder."
                );
                folders.insert(path);
            } else {
                ensure!(
                    entry.size <= 1 << 40
                        && valid_id(&entry.hash)
                        && entry.chunks.len() == entry.size.div_ceil(CHUNK),
                    "Invalid snapshot chunk references."
                );
                for (i, id) in entry.chunks.iter().enumerate() {
                    ensure!(valid_id(id), "Invalid snapshot chunk references.");
                    if seen.insert(id.as_str()) {
                        bytes += ciphertext_len(CHUNK.min(entry.size - i * CHUNK)) as u64;
                    }
                }
            }
            sizes.push(bytes);
        }
        Ok(sizes)
    }
}

pub(super) fn document_id(id: &str) -> bool {
    id.len() == 36 && uuid::Uuid::parse_str(id).is_ok()
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct Metadata {
    #[serde(rename = "type")]
    kind: String,
    visible_name: String,
    parent: Option<String>,
    #[serde(default)]
    pinned: bool,
    #[serde(default)]
    deleted: bool,
    #[serde(default)]
    last_opened_page: Value,
    #[serde(default)]
    last_modified: Value,
}

fn integer(value: &Value) -> Option<i64> {
    value.as_i64().or_else(|| value.as_str()?.parse().ok())
}

/// Encrypted objects referenced by the current signed snapshot, including
/// Trash. Historical revisions and uncommitted uploads are outside this view.
#[derive(Clone, Copy, Default)]
pub struct SnapshotUsage {
    pub revision: u64,
    pub total: u64,
    pub notebooks: u64,
    pub pdfs: u64,
    pub other: u64,
}

pub(super) struct Snapshot {
    pub head: Head,
    pub(super) usage: SnapshotUsage,
    pub(super) pins: Arc<HashSet<String>>,
    pin_status: Mutex<PinStatus>,
    pub docs: BTreeMap<String, Document>,
    members: HashMap<String, Vec<Arc<Entry>>>,
}

// Members are already in verified path order. A rename, favorite or
// move only changes metadata and shouldn't interrupt reading.
fn book_files(files: &[Arc<Entry>]) -> impl Iterator<Item = (&str, &str)> {
    files
        .iter()
        .filter(|f| &f.path[36..] != ".metadata")
        .map(|f| (f.path.as_str(), f.hash.as_str()))
}

impl Snapshot {
    pub fn contains(&self, id: &str) -> bool {
        self.docs.contains_key(id)
    }

    fn readable_files(&self, id: &str, max_bytes: usize) -> Result<&[Arc<Entry>]> {
        let files = self
            .members
            .get(id)
            .context("This document is unavailable.")?;
        let size = files.iter().map(|f| f.size).sum::<usize>();
        if max_bytes < MAX_DOCUMENT {
            ensure!(size <= max_bytes, super::DRAFT_LIMIT);
        }
        ensure!(
            files.len() <= 65535 && size <= MAX_DOCUMENT,
            "This document exceeds the 256 MiB read limit."
        );
        Ok(files)
    }

    fn content_revision(&self, id: &str, files: &[Arc<Entry>]) -> Option<u64> {
        let prior = self.docs.get(id)?;
        book_files(self.members.get(id)?)
            .eq(book_files(files))
            .then_some(prior.content_revision)
    }

    fn unchanged(&self, metadata: &Entry) -> Option<&Document> {
        let id = metadata.path.strip_suffix(".metadata")?;
        self.members
            .get(id)?
            .iter()
            .any(|file| file.as_ref() == metadata)
            .then(|| self.docs.get(id))?
    }
}

fn kind(folder: bool, files: &[Arc<Entry>]) -> &'static str {
    if folder {
        "folder"
    } else if files.iter().any(|file| &file.path[36..] == ".epub") {
        "epub"
    } else if files.iter().any(|file| &file.path[36..] == ".pdf") {
        "pdf"
    } else {
        "notebook"
    }
}

struct ManifestIndex {
    total_bytes: u64,
    document_bytes: HashMap<String, u64>,
    members: HashMap<String, Vec<Arc<Entry>>>,
    metadata: Vec<Arc<Entry>>,
    pins: HashSet<String>,
}

impl ManifestIndex {
    fn parse(plain: Zeroizing<Vec<u8>>, epoch: u64, manifest_id: String) -> Result<Self> {
        let mut total_bytes = ciphertext_len(plain.len()) as u64;
        let manifest: Manifest = decode(&plain)?;
        drop(plain);
        let sizes = manifest.validate_and_measure(epoch, &manifest_id)?;
        let mut document_bytes = HashMap::new();
        let mut members: HashMap<String, Vec<Arc<Entry>>> = HashMap::new();
        let mut metadata = Vec::new();
        let mut pins = HashSet::from([manifest_id]);
        for (entry, bytes) in manifest.entries.into_iter().zip(sizes) {
            total_bytes += bytes;
            if entry.dir {
                continue;
            }
            let file = Arc::new(entry);
            let Some(id) = file.path.get(..36).filter(|id| document_id(id)) else {
                continue;
            };
            let suffix = &file.path[36..];
            if !suffix.starts_with(['.', '/'])
                || matches!(
                    suffix.split('/').next(),
                    Some(".thumbnails" | ".local" | ".cache")
                )
            {
                continue;
            }
            if suffix == ".metadata" {
                ensure!(
                    file.size <= CHUNK,
                    "Document metadata exceeds the library limit."
                );
                pins.extend(file.chunks.iter().cloned());
                metadata.push(Arc::clone(&file));
            }
            *document_bytes.entry(id.to_string()).or_default() += bytes;
            members.entry(id.to_string()).or_default().push(file);
        }
        Ok(Self {
            total_bytes,
            document_bytes,
            members,
            metadata,
            pins,
        })
    }
}

impl Client {
    /// Stable across restarts, moves and unrelated signed revisions. Only
    /// read the verified manifest here, never fetch a page to check freshness.
    pub async fn handwriting_source(&self, id: &str, content_revision: u64) -> Result<[u8; 32]> {
        self.active()?;
        let snapshot = {
            let state = self.inner.session.lock().await;
            let doc = state
                .library
                .find(id)
                .context("This document is unavailable.")?;
            ensure!(
                !doc.pending && content_revision != 0 && doc.content_revision == content_revision,
                "This document has changed or is waiting for sync."
            );
            state
                .snapshot
                .clone()
                .context("No signed library is available.")?
        };
        let mut files = book_files(snapshot.readable_files(id, MAX_DOCUMENT)?).peekable();
        ensure!(
            files.peek().is_some(),
            "This document has no signed content."
        );
        let mut digest = Sha256::new();
        for (path, hash) in files {
            digest.update((path.len() as u32).to_be_bytes());
            digest.update(path.as_bytes());
            digest.update(hash.as_bytes());
        }
        Ok(digest.finalize().into())
    }

    pub(super) async fn load_snapshot(
        &self,
        head: &Head,
        offline: bool,
        previous: Option<&Snapshot>,
    ) -> Result<Snapshot> {
        let opened = self
            .read_object(
                "manifest",
                &head.manifest,
                ciphertext_len(16 * CHUNK),
                offline,
            )
            .await?;
        let plain = Zeroizing::new(opened.bytes);
        let epoch = self.epoch();
        let manifest_id = head.manifest.clone();
        // Parsing and indexing a large manifest can occupy a network worker
        // long enough to delay other windows and Screen Share.
        let ManifestIndex {
            total_bytes,
            document_bytes,
            members,
            mut metadata,
            pins,
        } = tokio::task::spawn_blocking(move || ManifestIndex::parse(plain, epoch, manifest_id))
            .await??;
        self.active()?;
        let mut docs = BTreeMap::new();
        // A pen stroke changes the signed manifest but leaves almost every
        // metadata descriptor intact. Reuse only exact signed file matches.
        if let Some(previous) = previous {
            metadata.retain(|file| {
                let Some(prior) = previous.unchanged(file) else {
                    return true;
                };
                let mut doc = prior.clone();
                doc.kind = kind(doc.kind == "folder", &members[&doc.id]).into();
                docs.insert(doc.id.clone(), doc);
                false
            });
        }
        for group in metadata.chunks(96) {
            for (path, bytes) in self.read_members(group, offline).await? {
                let id = path[..36].to_owned();
                let meta: Metadata = decode(&bytes).context("Invalid document metadata.")?;
                ensure!(
                    matches!(meta.kind.as_str(), "CollectionType" | "DocumentType"),
                    "Unsupported library item type."
                );
                let kind = kind(meta.kind == "CollectionType", &members[&id]);
                let modified = integer(&meta.last_modified)
                    .or_else(|| {
                        chrono::DateTime::parse_from_rfc3339(meta.last_modified.as_str()?)
                            .ok()
                            .map(|t| t.timestamp_millis())
                    })
                    .filter(|v| *v > 0);
                let parent = meta.parent.unwrap_or_default();
                docs.insert(
                    id.clone(),
                    Document {
                        title: if meta.visible_name.is_empty() {
                            id.clone()
                        } else {
                            meta.visible_name
                        },
                        id,
                        kind: kind.into(),
                        modified,
                        metadata_revision: head.sequence,
                        parent: parent.clone(),
                        last_opened_page: integer(&meta.last_opened_page)
                            .and_then(|v| v.try_into().ok()),
                        pinned: meta.pinned,
                        trash: meta.deleted || parent == "trash",
                        ..Default::default()
                    },
                );
            }
        }
        // Only the authenticated metadata distinguishes folders from notebooks.
        let mut usage = SnapshotUsage {
            revision: head.sequence,
            total: total_bytes,
            ..Default::default()
        };
        for (id, doc) in &mut docs {
            match doc.kind.as_str() {
                "notebook" => usage.notebooks += document_bytes[id],
                "pdf" => usage.pdfs += document_bytes[id],
                _ => {}
            }
            if doc.kind != "folder" {
                doc.content_revision = previous
                    .and_then(|snapshot| snapshot.content_revision(id, &members[id]))
                    .unwrap_or(head.sequence);
            }
        }
        usage.other = usage.total - usage.notebooks - usage.pdfs;
        if let Some(ciphertext) = opened.downloaded {
            self.save_objects(Downloads::from([(head.manifest.clone(), ciphertext)]))
                .await;
        }
        Ok(Snapshot {
            head: head.clone(),
            usage,
            pins: Arc::new(pins),
            pin_status: Mutex::new(PinStatus::Unchecked),
            docs,
            members,
        })
    }
}

#[cfg(test)]
mod tests {
    use super::read::ReadMode;
    use super::*;
    use crate::protocol::{
        Access,
        crypto::{self, digest},
    };
    use bytes::Bytes;
    use std::time::{Duration, Instant};

    fn encrypted(kind: &str, plain: &[u8]) -> Result<(String, Bytes)> {
        let mut padded = vec![0; ciphertext_len(plain.len()) - crypto::OVERHEAD];
        padded[..4].copy_from_slice(&(plain.len() as u32).to_be_bytes());
        padded[4..4 + plain.len()].copy_from_slice(plain);
        let bytes = crypto::seal(&[0; 32], &format!("rmcsv/v2/{kind}"), &[], &padded)?;
        Ok((digest(&bytes), bytes.into()))
    }

    async fn cached_reader(dir: &std::path::Path, head: &Head) -> Result<Client> {
        let reader = serde_json::from_value(serde_json::json!({
            "server":"","username":"","vault":"","seed":"","checkpoint":head,
            "grant":{"vault":"","recipient":"","ciphertext":"","signature":""}
        }))?;
        let access = Access {
            key: Zeroizing::new([0; 32]),
            token: Zeroizing::default(),
            epoch: 1,
            first: head.clone(),
        };
        Client::new(reqwest::Client::new(), dir.to_owned(), reader, access, true).await
    }

    #[tokio::test]
    async fn individual_reads_preserve_file_boundaries_and_validate_each_hash() -> Result<()> {
        let dir = std::env::temp_dir().join(format!("rmcsv-cache-{}", uuid::Uuid::new_v4()));
        let head = Head {
            vault: String::new(),
            parent: String::new(),
            signature: String::new(),
            sequence: 1,
            manifest: String::new(),
        };
        let client = cached_reader(&dir, &head).await?;
        let mut files = Vec::new();
        let mut expected = BTreeMap::new();
        let mut objects = Downloads::new();
        for (i, size) in [0, 73_000, 2 * CHUNK + 7, 11, CHUNK, 0, 81_000]
            .into_iter()
            .enumerate()
        {
            let path = format!("page-{i}");
            let mut data = vec![0; size];
            let mut chunks = Vec::new();
            for (part, bytes) in data.chunks_mut(CHUNK).enumerate() {
                bytes.fill((10 * i + part) as u8);
                let (id, body) = encrypted("chunk", bytes)?;
                objects.insert(id.clone(), body);
                chunks.push(id);
            }
            files.push(Arc::new(Entry {
                path: path.clone(),
                dir: false,
                size,
                chunks,
                hash: digest(&data),
            }));
            expected.insert(path, data);
        }
        // A second name for the same encrypted object must have its own
        // output bytes, and its own descriptor still needs verification.
        let shared = &files[1];
        files.push(Arc::new(Entry {
            path: "copy".into(),
            dir: false,
            size: shared.size,
            chunks: shared.chunks.clone(),
            hash: shared.hash.clone(),
        }));
        expected.insert("copy".into(), expected["page-1"].clone());
        client.inner.cache.as_ref().unwrap().put(&objects)?;
        let mut loaded = client.read_members(&files, true).await?;
        assert_eq!(loaded, expected);
        loaded.get_mut("copy").unwrap().fill(0);
        assert_eq!(loaded["page-1"], expected["page-1"]);
        assert!(
            client
                .read_group(files.clone(), ReadMode::Download)
                .await?
                .is_empty()
        );
        // A one-byte discrepancy fits the same padded ciphertext. Check the
        // second descriptor's plaintext length independently of its digest.
        let size = files[1].size;
        assert_eq!(ciphertext_len(size), ciphertext_len(size + 1));
        for (length, hash) in [
            (size, digest(b"wrong copy")),
            (size + 1, files[1].hash.clone()),
        ] {
            let copy = Arc::get_mut(files.last_mut().unwrap()).unwrap();
            copy.size = length;
            copy.hash = hash;
            for mode in [ReadMode::Download, ReadMode::Offline, ReadMode::Transient] {
                let err = client.read_group(files.clone(), mode).await.unwrap_err();
                assert_eq!(err.to_string(), "Document checksum failed.");
            }
        }
        drop(client);
        std::fs::remove_dir_all(dir)?;
        Ok(())
    }

    #[tokio::test]
    async fn verify_downloads_from_a_partial_cache() -> Result<()> {
        // A local cache and synthetic in-memory checkpoint. No server or saved login.
        let dir = std::env::temp_dir().join(format!("rmcsv-cache-{}", uuid::Uuid::new_v4()));
        let id = uuid::Uuid::new_v4().to_string();
        let meta = br#"{"visibleName":"Book","type":"DocumentType"}"#;
        let (meta_id, metadata) = encrypted("chunk", meta)?;
        let page = vec![42; CHUNK];
        let (page_id, chunk) = encrypted("chunk", &page)?;
        let (tail_id, tail) = encrypted("chunk", b"end")?;
        let mut book = page.repeat(4);
        book.extend_from_slice(b"end");
        let manifest = serde_json::json!({"version":2, "epoch":1, "entries":[
            {"path":format!("{id}.metadata"),"size":meta.len(),"hash":digest(meta),"chunks":[meta_id]},
            {"path":format!("{id}.pdf"),"size":book.len(),"hash":digest(&book),
             "chunks":[page_id,page_id,page_id,page_id,tail_id]}
        ]});
        let (manifest_id, body) = encrypted("manifest", &serde_json::to_vec(&manifest)?)?;
        let head = Head {
            vault: String::new(),
            parent: String::new(),
            signature: String::new(),
            sequence: 1,
            manifest: manifest_id.clone(),
        };
        let mut client = cached_reader(&dir, &head).await?;
        let cache = client.inner.cache.as_ref().unwrap();
        cache.put(&Downloads::from([
            (manifest_id.clone(), body.clone()),
            (meta_id.clone(), metadata.clone()),
        ]))?;
        let snapshot = Arc::new(client.load_snapshot(&head, true, None).await?);
        {
            let mut state = client.inner.session.lock().await;
            state.library = snapshot.project(&[], false)?;
            state.snapshot = Some(snapshot.clone());
        }

        // Retain the loaded snapshot but start with missing pinned writes.
        let partial = dir.join("partial");
        std::fs::create_dir(&partial)?;
        Arc::get_mut(&mut client.inner).unwrap().cache =
            Some(crate::protocol::Cache::new(&partial)?);
        let cache = client.inner.cache.as_ref().unwrap();
        cache.pin(snapshot.pins.clone());
        assert!(!client.has_ink_files(&id, head.sequence).await?);
        assert!(client.has_ink_files(&id, head.sequence + 1).await.is_err());
        for (trash, pending) in [(true, false), (false, true), (false, false)] {
            {
                let mut state = client.inner.session.lock().await;
                let item = &mut Arc::make_mut(&mut state.library.docs)[0];
                item.trash = trash;
                item.pending = pending;
            }
            let available = !trash && !pending;
            assert_eq!(
                client.has_ink_files(&id, head.sequence).await.is_ok(),
                available
            );
            assert_eq!(
                client.ink_files(&id, head.sequence).await.is_ok(),
                available
            );
        }
        assert!(
            snapshot
                .missing_pins(cache)
                .contains(head.manifest.as_str())
        );
        cache.put(&Downloads::from([(manifest_id, body)]))?;
        let missing = snapshot.missing_pins(cache);
        assert_eq!(missing.len(), 1);
        let repairs = snapshot.missing_metadata(&missing);
        assert_eq!(repairs.len(), 1);
        assert_eq!(repairs[0].chunks[0], meta_id);

        let limit = book.len() + meta.len();
        let error = client.open_with_limit(&id, limit - 1).await.unwrap_err();
        assert_eq!(error.to_string(), crate::protocol::DRAFT_LIMIT);
        cache.put(&Downloads::from([(page_id, chunk), (tail_id, tail)]))?;
        assert!(client.offline_files().await?.documents.is_empty());
        *snapshot.pin_status.lock().await =
            PinStatus::RetryAt(Instant::now() + Duration::from_secs(60));
        client.repair_pins(&snapshot, false).await?;
        cache.put(&Downloads::from([(meta_id, metadata)]))?;
        assert!(client.download(&id, head.sequence + 1).await.is_err());
        client.download(&id, head.sequence).await?;
        assert!(matches!(
            *snapshot.pin_status.lock().await,
            PinStatus::Complete
        ));
        assert!(client.offline_files().await?.documents.contains(&id));
        let files = snapshot.readable_files(&id, limit)?;
        assert!(
            client
                .read_group(files.to_vec(), ReadMode::Download)
                .await?
                .is_empty()
        );
        client.inner.session.lock().await.library.offline = true;
        let (_, opened) = client.open_with_limit(&id, limit).await?;
        assert_eq!(opened[&format!("{id}.pdf")], book);
        let mut wrong: Entry = serde_json::from_value(manifest["entries"][1].clone())?;
        wrong.hash = digest(b"different");
        assert!(
            client
                .read_group(vec![Arc::new(wrong)], ReadMode::Download)
                .await
                .is_err()
        );
        drop(client);
        std::fs::remove_dir_all(dir)?;
        Ok(())
    }
}
