//! Sync portable recognition results only. The relay sees keyed handles,
//! keyed versions and padded ciphertext, never the document ID or search keys.
use super::{Client, crypto, snapshot::document_id, transport};
use anyhow::{Result, anyhow, bail, ensure};
use hkdf::Hkdf;
use reqwest::StatusCode;
use serde::Deserialize;
use sha2::Sha256;
use std::{collections::HashMap, time::Duration};
use zeroize::Zeroizing;

const DOMAIN: &str = "rmcsv/v2/handwriting/record/v1";
const MAX_PACKET: usize = 32 << 20;
const VERSION_LEN: usize = 32;
const CURSOR: &str = "X-Rmcsv-Index";

#[derive(Deserialize)]
pub struct InkInventory {
    revision: u64,
    cursor: String,
    records: HashMap<String, String>,
}

pub struct InkSlot {
    handle: String,
    version: [u8; VERSION_LEN],
}

impl InkInventory {
    pub fn contains(&self, slot: &InkSlot) -> bool {
        self.records
            .get(&slot.handle)
            .is_some_and(|v| *v == hex::encode(slot.version))
    }

    // One handle per book. Either projection can supply lines for reuse,
    // but the reader checks their sheet fingerprints before using them.
    pub fn lookup(&self, client: &Client, id: &str, source: &[u8; 32]) -> Option<InkSlot> {
        let slot = client.ink_slot(id, source).ok()?;
        self.records.get(&slot.handle)?;
        if self.contains(&slot) {
            return Some(slot);
        }
        let updated = client.ink_slot_for_order(id, source, true).ok()?;
        self.contains(&updated).then_some(updated)
    }
}

impl InkSlot {
    fn binding(&self, client: &Client) -> String {
        format!(
            "{}:{}:{}:{}",
            client.vault_id(),
            client.epoch(),
            self.handle,
            hex::encode(self.version)
        )
    }
}

fn identifier(master: &[u8], domain: &[u8], info: &[u8]) -> Result<[u8; 32]> {
    let mut result = [0; 32];
    Hkdf::<Sha256>::new(Some(domain), master)
        .expand(info, &mut result)
        .map_err(|_| anyhow!("Could not derive handwriting address."))?;
    Ok(result)
}

impl Client {
    pub fn ink_slot(&self, id: &str, source: &[u8; 32]) -> Result<InkSlot> {
        self.ink_slot_for_order(id, source, false)
    }

    pub fn ink_slot_for_order(
        &self,
        id: &str,
        source: &[u8; 32],
        order_v2: bool,
    ) -> Result<InkSlot> {
        self.active()?;
        ensure!(document_id(id), "Invalid document.");
        let address = identifier(
            self.key(),
            b"rmcsv/v2/handwriting/address/v1",
            id.as_bytes(),
        )?;
        let mut context = [0; 64];
        context[..32].copy_from_slice(&address);
        context[32..].copy_from_slice(source);
        let domain = if order_v2 {
            b"rmcsv/v2/handwriting/version/v2"
        } else {
            b"rmcsv/v2/handwriting/version/v1"
        };
        let version = identifier(self.key(), domain, &context)?;
        Ok(InkSlot {
            handle: hex::encode(address),
            version,
        })
    }

    pub async fn ink_inventory(&self) -> Result<InkInventory> {
        ensure!(
            !self.inner.session.lock().await.library.offline,
            "Library is offline."
        );
        let data = self.get("/handwriting", 3 << 20).await?;
        let index: InkInventory = transport::decode(&data)?;
        ensure!(
            crypto::valid_id(&index.cursor)
                && index.records.len() <= 16384
                && index
                    .records
                    .iter()
                    .all(|(handle, tag)| crypto::valid_id(handle) && crypto::valid_id(tag)),
            "Invalid handwriting inventory."
        );
        let session = self.inner.session.lock().await;
        ensure!(
            !session.library.offline && session.library.revision == index.revision,
            "Wait for the library to finish syncing."
        );
        Ok(index)
    }

    pub async fn download_ink(&self, slot: &InkSlot) -> Result<Zeroizing<Vec<u8>>> {
        let mut packet = Zeroizing::new(
            self.get(&format!("/handwriting/{}", slot.handle), MAX_PACKET)
                .await?,
        );
        ensure!(
            packet.len() >= VERSION_LEN + crypto::ciphertext_len(0)
                && packet.starts_with(&slot.version),
            "Handwriting has changed."
        );
        let client = self.clone();
        let binding = slot.binding(self);
        tokio::task::spawn_blocking(move || {
            let clear = crypto::unseal(
                client.key(),
                DOMAIN,
                binding.as_bytes(),
                &mut packet[VERSION_LEN..],
            )?;
            let size = u32::from_be_bytes(clear[..4].try_into()?) as usize;
            ensure!(
                size <= MAX_PACKET && VERSION_LEN + crypto::ciphertext_len(size) == packet.len(),
                "Invalid handwriting size."
            );
            client.active()?;
            Ok(Zeroizing::new(crypto::take_plaintext(
                packet,
                VERSION_LEN + 4,
                size,
            )))
        })
        .await?
    }

    pub async fn upload_ink(
        &self,
        index: &InkInventory,
        slot: &InkSlot,
        raw: Zeroizing<Vec<u8>>,
    ) -> Result<()> {
        ensure!(
            raw.len() <= MAX_PACKET
                && crypto::ciphertext_len(raw.len()) + VERSION_LEN <= MAX_PACKET,
            "Handwriting record is too large."
        );
        let client = self.clone();
        let binding = slot.binding(self);
        let version = slot.version;
        let body = tokio::task::spawn_blocking(move || -> Result<_> {
            client.active()?;
            let len = crypto::ciphertext_len(raw.len());
            // Reserve both prefixes once, then encrypt and frame in place.
            let mut padded = Zeroizing::new(Vec::with_capacity(len + VERSION_LEN));
            let length = (raw.len() as u32).to_be_bytes();
            padded.extend_from_slice(&raw);
            drop(raw);
            padded.resize(len - crypto::OVERHEAD - 4, 0);
            let mut bytes = crypto::seal_with_payload(
                client.key(),
                DOMAIN,
                binding.as_bytes(),
                &length,
                padded,
            )?;
            bytes.splice(..0, version);
            Ok(bytes)
        })
        .await??;
        let request = self
            .http()
            .put(format!("{}/handwriting/{}", self.vault_url(), slot.handle))
            .header(CURSOR, &index.cursor)
            .body(body)
            .timeout(Duration::from_secs(60));
        match self.request(request).await?.status() {
            StatusCode::NO_CONTENT => Ok(()),
            StatusCode::CONFLICT => bail!("The library changed during handwriting sync."),
            StatusCode::TOO_MANY_REQUESTS => bail!("Handwriting storage is full."),
            _ => bail!("Could not sync handwriting."),
        }
    }

    pub async fn clear_shared_ink(&self) -> Result<()> {
        let index = self.ink_inventory().await?;
        let request = self
            .http()
            .delete(format!("{}/handwriting", self.vault_url()))
            .header(CURSOR, index.cursor)
            .timeout(Duration::from_secs(30));
        ensure!(
            self.request(request).await?.status() == StatusCode::NO_CONTENT,
            "Could not clear synced handwriting. Refresh and try again."
        );
        Ok(())
    }
}
