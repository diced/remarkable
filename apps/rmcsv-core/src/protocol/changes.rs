use super::{
    Client, DRAFT_LIMIT, Document, Library, MAX_UPLOAD, Session,
    crypto::{self, seal, seal_with_payload, unseal, valid_id},
    snapshot::document_id,
    transport::{Offline, ResponseTooLarge, decode},
};
use anyhow::{Context, Result, bail, ensure};
use base64::{Engine, engine::general_purpose::STANDARD};
use bytes::Bytes;
use rand::{RngCore, rngs::OsRng};
use reqwest::StatusCode;
use serde::{Deserialize, Serialize};
use std::{
    collections::{BTreeMap, HashSet},
    sync::{
        Arc,
        atomic::{AtomicUsize, Ordering},
    },
    time::Duration,
};
use zeroize::Zeroizing;

const MAX_HEADER: usize = 8192;
pub(super) const MAX_CHANGES: usize = 32;

/// The PUT may already have reached the relay. Require a fresh view before
/// the user decides whether another submission is necessary.
#[derive(Debug)]
pub struct UnconfirmedChange;

impl std::fmt::Display for UnconfirmedChange {
    fn fmt(&self, out: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        out.write_str("Could not confirm this change. Refresh the library before trying again.")
    }
}
impl std::error::Error for UnconfirmedChange {}
const BODY: &str = "rmcsv/v2/proposal";
const PREVIEW: &str = "rmcsv/v2/proposal-preview";

// Hand off views into the existing encrypted buffer as the HTTP client
// requests them. Count the file only, excluding framing and the final tag.
#[derive(Clone)]
struct UploadMeter {
    size: usize,
    sent: Arc<AtomicUsize>,
}

impl UploadMeter {
    fn attach(&self, request: reqwest::RequestBuilder, packet: Bytes) -> reqwest::RequestBuilder {
        let length = packet.len();
        let chunks = self
            .clone()
            .chunks(packet)
            .map(Ok::<_, std::convert::Infallible>);
        request
            .header(reqwest::header::CONTENT_LENGTH, length)
            .body(reqwest::Body::wrap_stream(futures_util::stream::iter(
                chunks,
            )))
    }

    fn chunks(self, mut packet: Bytes) -> impl Iterator<Item = Bytes> {
        std::iter::from_fn(move || {
            if packet.is_empty() {
                return None;
            }
            let chunk = packet.split_to(packet.len().min(64 << 10));
            let remaining = packet.len().saturating_sub(crypto::TAG);
            let current = self.size.saturating_sub(remaining);
            // A retry starts at byte zero and reuses the same proposal ID.
            self.sent.fetch_max(current, Ordering::Relaxed);
            Some(chunk)
        })
    }
}

#[derive(Clone, Debug, Serialize, Deserialize, PartialEq, Eq)]
#[serde(tag = "action", rename_all = "lowercase")]
pub enum Change {
    Upload {
        parent: String,
        name: String,
        format: String,
    },
    Folder {
        parent: String,
        name: String,
    },
    Rename {
        document: String,
        name: String,
    },
    Move {
        document: String,
        parent: String,
    },
    Restore {
        document: String,
        parent: String,
    },
    Favorite {
        document: String,
        favorite: bool,
    },
    Trash {
        document: String,
    },
}

impl Change {
    /// Spare capacity to frame and encrypt a file in its input buffer.
    pub const UPLOAD_OVERHEAD: usize = crypto::OVERHEAD + 4 + MAX_HEADER;

    pub(super) fn document(&self) -> Option<&str> {
        match self {
            Self::Upload { .. } | Self::Folder { .. } => None,
            Self::Move { document, .. }
            | Self::Restore { document, .. }
            | Self::Rename { document, .. }
            | Self::Favorite { document, .. }
            | Self::Trash { document } => Some(document),
        }
    }
    pub(super) fn parent(&self) -> Option<&str> {
        match self {
            Self::Upload { parent, .. }
            | Self::Folder { parent, .. }
            | Self::Move { parent, .. }
            | Self::Restore { parent, .. } => Some(parent),
            _ => None,
        }
    }
    pub(super) fn name(&self) -> Option<&str> {
        match self {
            Self::Upload { name, .. } | Self::Folder { name, .. } | Self::Rename { name, .. } => {
                Some(name)
            }
            _ => None,
        }
    }
    pub fn validate(&self, sending: bool) -> Result<()> {
        if let Some(name) = self.name() {
            ensure!(
                !name.trim().is_empty()
                    && !name.contains(['/', '\\'])
                    && !name.chars().any(char::is_control)
                    && name.len() <= if sending { 512 } else { 1024 },
                "Choose a name without slashes or control characters, up to 512 UTF-8 bytes."
            );
        }
        if let Some(id) = self.document() {
            ensure!(document_id(id), "Invalid document identifier.");
        }
        if let Some(parent) = self.parent() {
            ensure!(
                parent.is_empty() || document_id(parent),
                "Invalid destination folder."
            );
        }
        if let Self::Upload { format, .. } = self {
            ensure!(
                matches!(format.as_str(), "pdf" | "epub" | "rmdoc"),
                "Choose a PDF, EPUB or .rmdoc file."
            );
        }
        Ok(())
    }
}

#[derive(Clone, Serialize, Deserialize, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub(super) struct Header {
    version: u8,
    base: String,
    pub created: Option<i64>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub depends_on: Vec<String>,
    #[serde(flatten)]
    pub change: Change,
}

#[derive(Deserialize)]
pub(super) struct Row {
    id: String,
    #[serde(default)]
    conflict: bool,
    preview: Option<String>,
}

#[derive(Clone, PartialEq, Eq)]
pub(super) struct Pending {
    pub id: String,
    pub conflict: bool,
    pub header: Option<Header>,
    preview: Option<String>,
}

impl Pending {
    // The public envelope marker is only a display hint. Leave the header
    // absent so this client cannot project or act on an unverified change.
    pub(super) fn waiting_for_mcp_sync(&self) -> bool {
        !self.conflict
            && self.header.is_none()
            && self.preview.as_ref().is_some_and(|preview| {
                STANDARD.decode(preview).is_ok_and(|bytes| {
                    bytes.starts_with(b"rmcsv-mcp-v1")
                        && bytes.len() > crypto::OVERHEAD + 4
                        && bytes.len() <= Change::UPLOAD_OVERHEAD
                })
            })
    }

    pub fn upload_id(&self) -> Option<String> {
        matches!(self.header.as_ref()?.change, Change::Upload { .. }).then(|| self.target())
    }

    pub fn target(&self) -> String {
        if let Some(id) = self.header.as_ref().and_then(|h| h.change.document()) {
            return id.to_owned();
        }
        // The tablet uses the same deterministic UUID while importing new items.
        let id = &self.id;
        format!(
            "{}-{}-4{}-8{}-{}",
            &id[..8],
            &id[8..12],
            &id[13..16],
            &id[17..20],
            &id[20..32]
        )
    }
}

impl Client {
    pub(super) fn validate_changes(rows: &[Row]) -> Result<()> {
        let mut seen = HashSet::new();
        ensure!(
            rows.len() <= MAX_CHANGES
                && rows.iter().all(|row| valid_id(&row.id)
                    && seen.insert(&row.id)
                    && row
                        .preview
                        .as_ref()
                        .is_none_or(|value| value.len() <= 12000)),
            "Invalid encrypted change list."
        );
        Ok(())
    }

    fn proposal_aad(&self, id: &str, label: &str) -> String {
        format!("{label}\0{}\0{id}", self.vault_id())
    }

    fn open_change(
        &self,
        id: &str,
        bytes: Vec<u8>,
        preview: bool,
        keep_file: bool,
    ) -> Result<(Header, Vec<u8>)> {
        let label = if preview { PREVIEW } else { BODY };
        let mut packet = Zeroizing::new(bytes);
        let clear = unseal(
            self.key(),
            label,
            self.proposal_aad(id, label).as_bytes(),
            &mut packet,
        )?;
        let length = u32::from_be_bytes(
            clear
                .get(..4)
                .context("Missing change header.")?
                .try_into()?,
        ) as usize;
        ensure!(
            (1..=MAX_HEADER).contains(&length) && length <= clear.len() - 4,
            "Invalid encrypted change header."
        );
        let header: Header = decode(&clear[4..4 + length])?;
        ensure!(
            header.version == 1
                && !header.base.is_empty()
                && header.depends_on.len() <= MAX_CHANGES
                && header.depends_on.iter().all(|id| valid_id(id)),
            "Invalid encrypted change."
        );
        header.change.validate(false)?;
        let file = &clear[length + 4..];
        if !preview && matches!(header.change, Change::Upload { .. }) {
            ensure!(
                (1..=MAX_UPLOAD).contains(&file.len()),
                "Invalid upload size."
            );
        } else {
            ensure!(file.is_empty(), "Unexpected change payload.");
        }
        let size = file.len();
        let payload = if keep_file {
            crypto::take_plaintext(packet, length + 4, size)
        } else {
            Vec::new()
        };
        Ok((header, payload))
    }

    async fn proposal(&self, id: &str, max_bytes: usize) -> Result<Option<Vec<u8>>> {
        ensure!(valid_id(id), "Invalid change identifier.");
        let response = self
            .get_optional(
                &format!("/proposals/{id}"),
                max_bytes.min(MAX_UPLOAD) + Change::UPLOAD_OVERHEAD,
                true,
            )
            .await;
        match response {
            Err(e) if max_bytes < MAX_UPLOAD && e.is::<ResponseTooLarge>() => bail!(DRAFT_LIMIT),
            other => other,
        }
    }

    pub(super) async fn pending(&self, rows: Vec<Row>, known: &[Pending]) -> Result<Vec<Pending>> {
        let mut items = Vec::with_capacity(rows.len());
        for row in rows {
            let old = known
                .iter()
                .find(|p| p.id == row.id && p.preview == row.preview);
            let header = if let Some(header) = old.and_then(|p| p.header.as_ref()) {
                Some(header.clone())
            } else if let Some(preview) = &row.preview {
                STANDARD
                    .decode(preview)
                    .ok()
                    .and_then(|bytes| self.open_change(&row.id, bytes, true, false).ok())
                    .map(|pair| pair.0)
            } else {
                // Older changes do not have previews. Read one at a time and keep only the header.
                let Some(body) = self.proposal(&row.id, MAX_UPLOAD).await? else {
                    continue;
                };
                let client = self.clone();
                let id = row.id.clone();
                tokio::task::spawn_blocking(move || client.open_change(&id, body, false, false))
                    .await?
                    .ok()
                    .map(|pair| pair.0)
            };
            items.push(Pending {
                id: row.id,
                conflict: row.conflict,
                header,
                preview: row.preview,
            });
        }
        Ok(items)
    }

    async fn original(&self, item: &Pending, max_bytes: usize) -> Result<Vec<u8>> {
        let state = self.inner.session.lock().await;
        self.active()?;
        let retained = state
            .latest_upload
            .as_ref()
            .filter(|(id, _)| id == &item.id)
            .map(|(_, body)| body.clone());
        let offline = state.library.offline;
        drop(state);
        let bytes = if let Some(body) = retained {
            // Avoid a full allocation and decryption for an upload that
            // cannot possibly fit, even with the largest legal header.
            ensure!(
                body.len() <= max_bytes.saturating_add(Change::UPLOAD_OVERHEAD),
                DRAFT_LIMIT
            );
            body
        } else {
            ensure!(!offline, "Reconnect to download this pending upload.");
            self.proposal(&item.id, max_bytes)
                .await?
                .context("This upload has already synced. Refresh to open the tablet copy.")?
                .into()
        };
        let client = self.clone();
        let id = item.id.clone();
        let (header, file) =
            tokio::task::spawn_blocking(move || client.open_change(&id, bytes.into(), false, true))
                .await??;
        self.active()?;
        ensure!(
            matches!(header.change, Change::Upload { .. }) && Some(&header) == item.header.as_ref(),
            "The encrypted original disagrees with its preview."
        );
        Ok(file)
    }

    pub async fn recover(&self, id: &str) -> Result<Vec<u8>> {
        let state = self.inner.session.lock().await;
        let item = state
            .pending
            .iter()
            .find(|p| p.id == id && p.upload_id().is_some())
            .context("This upload is no longer pending.")?
            .clone();
        drop(state);
        self.original(&item, MAX_UPLOAD).await
    }

    pub(super) async fn pending_files(
        &self,
        doc: &Document,
        item: &Pending,
        max_bytes: usize,
    ) -> Result<BTreeMap<String, Vec<u8>>> {
        let Some(Change::Upload { format, .. }) = item.header.as_ref().map(|h| &h.change) else {
            bail!("Invalid upload.")
        };
        let id = &doc.id;
        let mut files = BTreeMap::from([(
            format!("{id}.{format}"),
            self.original(item, max_bytes).await?,
        )]);
        if format != "rmdoc" {
            let content = serde_json::json!({"fileType":format,"formatVersion":1,"pages":[],"pageCount":0,"orientation":"portrait"});
            let metadata = serde_json::json!({"type":"DocumentType","visibleName":doc.title,"parent":doc.parent,"pinned":doc.pinned,"lastModified":doc.modified});
            files.insert(format!("{id}.content"), serde_json::to_vec(&content)?);
            files.insert(format!("{id}.metadata"), serde_json::to_vec(&metadata)?);
        }
        Ok(files)
    }

    fn encode_change(
        &self,
        id: &str,
        header: &Header,
        payload: Zeroizing<Vec<u8>>,
    ) -> Result<(String, Bytes)> {
        let mut clear = Zeroizing::new(Vec::with_capacity(MAX_HEADER + 4));
        clear.resize(4, 0);
        serde_json::to_writer(&mut *clear, header)?;
        let n = clear.len() - 4;
        ensure!(n <= MAX_HEADER, "The change details are too long.");
        clear[..4].copy_from_slice(&(n as u32).to_be_bytes());
        let preview = STANDARD.encode(seal(
            self.key(),
            PREVIEW,
            self.proposal_aad(id, PREVIEW).as_bytes(),
            &clear,
        )?);
        let body = seal_with_payload(
            self.key(),
            BODY,
            self.proposal_aad(id, BODY).as_bytes(),
            &clear,
            payload,
        )?;
        Ok((preview, Bytes::from(body)))
    }

    async fn deposit(
        &self,
        id: &str,
        preview: &str,
        body: Bytes,
        meter: Option<UploadMeter>,
    ) -> Result<()> {
        let url = format!("{}/proposals/{id}", self.vault_url());
        // A disconnect after PUT can hide a successful commit. Retry exactly
        // the original ciphertext, then look for its authenticated receipt.
        let mut delay = 1;
        for attempt in 0..2 {
            if attempt > 0 {
                tokio::time::sleep(Duration::from_secs(delay)).await;
            }
            let request = self
                .http()
                .put(&url)
                .header("Content-Type", "application/octet-stream")
                .header("X-Rmcsv-Change-Preview", preview)
                .timeout(Duration::from_secs(180));
            let request = match &meter {
                Some(meter) => meter.attach(request, body.clone()),
                None => request.body(body.clone()),
            };
            let response = match self.request(request).await {
                Ok(response) => response,
                Err(err) if err.is::<Offline>() => continue,
                Err(err) => return Err(err),
            };
            if response.status() == StatusCode::NO_CONTENT {
                return Ok(());
            }
            if response.status().is_server_error() {
                delay = response
                    .headers()
                    .get("Retry-After")
                    .and_then(|v| v.to_str().ok()?.parse().ok())
                    .unwrap_or(1);
                if delay > 10 {
                    break;
                }
                continue;
            }
            if attempt > 0 {
                break;
            }
            if response.status() == StatusCode::TOO_MANY_REQUESTS {
                bail!("The pending change queue is full. Wait for the tablet to sync.");
            }
            bail!("The server did not accept this change.");
        }
        if let Ok(state) = self.desktop_state().await
            && state
                .proposals
                .iter()
                .any(|r| r.id == id && r.preview.as_deref() == Some(preview))
        {
            return Ok(());
        }
        bail!(UnconfirmedChange)
    }

    /// An upload-only client never opens its own pending preview. Drop
    /// the encrypted original before preparing the next large file.
    pub async fn release_upload_preview(&self) {
        self.inner.session.lock().await.latest_upload = None;
    }

    pub async fn submit_at(
        &self,
        expected: &Library,
        change: Change,
        file: Option<Vec<u8>>,
    ) -> Result<Library> {
        self.submit_at_with_progress(expected, change, file, None)
            .await
    }

    /// Pass a fresh zeroed counter per upload to observe file bytes handed
    /// to HTTP. Only a successful result confirms the relay accepted the file.
    pub async fn submit_at_with_progress(
        &self,
        expected: &Library,
        change: Change,
        file: Option<Vec<u8>>,
        sent: Option<Arc<AtomicUsize>>,
    ) -> Result<Library> {
        let _update = self.inner.updates.lock().await;
        let state = self.inner.session.lock().await;
        self.active()?;
        ensure!(
            state.library.writable && !state.library.offline,
            "Reconnect to a writable library before making changes."
        );
        ensure!(
            expected.same_view(&state.library),
            "The library changed. Review the updated files and try again."
        );
        ensure!(
            state.pending.len() < MAX_CHANGES,
            "The change queue is full. Wait for the tablet to sync."
        );
        change.validate(true)?;
        ensure!(
            matches!(change, Change::Upload { .. }) == file.is_some(),
            "Only uploads require file data."
        );
        let uploading = file.is_some();
        let meter = file.as_ref().zip(sent).map(|(bytes, sent)| UploadMeter {
            size: bytes.len(),
            sent,
        });
        let header = Header {
            version: 1,
            base: state.reader.checkpoint.signature.clone(),
            created: Some(chrono::Utc::now().timestamp_millis()),
            depends_on: state.dependencies(&change)?,
            change,
        };
        let mut next = state.pending.clone();
        let snapshot = state.snapshot.clone().context("Open the library first.")?;
        drop(state);
        let mut raw_id = [0; 32];
        OsRng.try_fill_bytes(&mut raw_id)?;
        let id = hex::encode(raw_id);
        let client = self.clone();
        let (id, header, preview, body) = tokio::task::spawn_blocking(move || {
            let payload = Zeroizing::new(file.unwrap_or_default());
            if let Change::Upload { format, .. } = &header.change {
                super::upload::validate(format, &payload)?;
            }
            let (preview, body) = client.encode_change(&id, &header, payload)?;
            Ok::<_, anyhow::Error>((id, header, preview, body))
        })
        .await??;
        next.push(Pending {
            id: id.clone(),
            header: Some(header),
            preview: Some(preview.clone()),
            conflict: false,
        });
        let library = snapshot.project(&next, true)?;
        self.deposit(&id, &preview, body.clone(), meter).await?;
        let mut state = self.inner.session.lock().await;
        self.active()?;
        if uploading {
            state.latest_upload = Some((id, body));
        }
        state.pending = next;
        state.library = library.clone();
        Ok(library)
    }

    pub async fn dismiss(&self, id: &str) -> Result<Library> {
        let _update = self.inner.updates.lock().await;
        let state = self.inner.session.lock().await;
        ensure!(
            state.library.writable && state.pending.iter().any(|p| p.id == id && p.conflict),
            "This conflict cannot be dismissed."
        );
        drop(state);
        let request = self
            .http()
            .delete(format!("{}/proposals/{id}", self.vault_url()))
            .timeout(Duration::from_secs(20));
        let response = self.request(request).await?;
        ensure!(
            matches!(
                response.status(),
                StatusCode::NO_CONTENT | StatusCode::NOT_FOUND
            ),
            "Could not dismiss that conflict."
        );
        let mut state = self.inner.session.lock().await;
        self.active()?;
        state.pending.retain(|item| item.id != id);
        if state
            .latest_upload
            .as_ref()
            .is_some_and(|(key, _)| key == id)
        {
            state.latest_upload = None;
        }
        state.library = state.replay(&state.pending)?;
        Ok(state.library.clone())
    }
}

impl Session {
    fn replay(&self, pending: &[Pending]) -> Result<Library> {
        self.snapshot
            .as_ref()
            .context("Open the library first.")?
            .project(pending, self.library.writable)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn pending_mcp_hint_never_grants_access_or_masks_conflicts() {
        let mut packet = [0; 128];
        packet[..12].copy_from_slice(b"rmcsv-mcp-v1");
        let mut item = Pending {
            id: "a".repeat(64),
            conflict: false,
            header: None,
            preview: Some(STANDARD.encode(packet)),
        };
        assert!(item.waiting_for_mcp_sync());
        assert!(item.upload_id().is_none());
        item.conflict = true;
        assert!(!item.waiting_for_mcp_sync());
        item.conflict = false;
        for preview in [
            STANDARD.encode(&packet[..12]),
            STANDARD.encode([0; 128]),
            "bad!".into(),
        ] {
            item.preview = Some(preview);
            assert!(!item.waiting_for_mcp_sync());
        }
    }

    #[test]
    fn upload_progress_counts_only_payload_and_never_recounts_retries() {
        const PREFIX: usize = 257;
        let sent = Arc::new(AtomicUsize::new(0));
        let size = 157_000;
        let packet = Bytes::from(vec![0; PREFIX + size + crypto::TAG]);
        let meter = UploadMeter {
            size,
            sent: sent.clone(),
        };
        let mut first = meter.clone().chunks(packet.clone());
        assert_eq!(sent.load(Ordering::Relaxed), 0);
        let chunk = first.next().unwrap();
        assert_eq!(chunk.as_ptr(), packet.as_ptr());
        assert_eq!(sent.load(Ordering::Relaxed), chunk.len() - PREFIX);
        let consumed = chunk.len() + first.next().unwrap().len();
        assert_eq!(sent.load(Ordering::Relaxed), consumed - PREFIX);
        drop(first);

        let mut offset = 0;
        for chunk in meter.chunks(packet.clone()) {
            assert_eq!(chunk.as_ptr(), packet[offset..].as_ptr());
            offset += chunk.len();
            let current = (offset.max(consumed) - PREFIX).min(size);
            assert_eq!(sent.load(Ordering::Relaxed), current);
        }
        assert_eq!(offset, packet.len());
        assert_eq!(sent.load(Ordering::Relaxed), size);
    }

    #[test]
    fn upload_stream_sets_ciphertext_length_without_counting_unsent_data() {
        let meter = UploadMeter {
            size: 1,
            sent: Arc::default(),
        };
        let packet = Bytes::from(vec![0; 257 + meter.size + crypto::TAG]);
        let request = reqwest::Client::new().put("http://127.0.0.1/proposals/test");
        let request = meter.attach(request, packet.clone()).build().unwrap();
        assert_eq!(
            request.headers()[reqwest::header::CONTENT_LENGTH],
            packet.len().to_string()
        );
        assert_eq!(meter.sent.load(Ordering::Relaxed), 0);
        assert_eq!(meter.clone().chunks(packet.clone()).next().unwrap(), packet);
        assert_eq!(meter.sent.load(Ordering::Relaxed), 1);
    }
}
