//! One encrypted index per document. Remembered readers keep every record
//! on disk independently of the offline file cache. Temporary sessions use RAM.
use super::super::{Client, crypto, snapshot::document_id};
use super::Index;
use anyhow::{Result, ensure};
use hkdf::Hkdf;
use redb::{ReadableDatabase, ReadableTableMetadata, TableDefinition, TableError};
use sha2::Sha256;
use std::collections::HashMap;
use zeroize::Zeroizing;

const LABEL: &str = "rmcsv/local/handwriting/v1";
// Defensive bound for a single serialized document, including its posting
// lists. There is no aggregate quota for the persistent index.
const RECORD_LIMIT: usize = 128 << 20;
const SESSION_BUDGET: u64 = 64 << 20;
const RECORDS: TableDefinition<&str, &[u8]> = TableDefinition::new("handwriting");
const OLD_SIZES: TableDefinition<&str, (u64, u64)> =
    TableDefinition::new("handwriting_size_and_age");
const KEY_BYTES: usize = 32;

#[derive(Default)]
pub(crate) struct Handwriting {
    generation: u64,
    index: Index,
    memory: HashMap<String, Vec<u8>>,
}

impl Handwriting {
    fn put(&mut self, key: String, packet: Vec<u8>) -> bool {
        let size = packet.len() as u64;
        if size > SESSION_BUDGET {
            return false;
        }
        self.index.remove(&key);
        while self.index.inventory.bytes + size > SESSION_BUDGET {
            let Some((_, oldest)) = self.index.recent.first().cloned() else {
                return false;
            };
            self.index.remove(&oldest);
            self.memory.remove(oldest.as_ref());
        }
        self.index
            .insert(&key, size, self.index.clock.saturating_add(1));
        self.memory.insert(key, packet);
        true
    }
}

impl Client {
    pub const HANDWRITING_LIMIT: usize = RECORD_LIMIT;

    /// Capture once at the start of a search or indexing pass. A clear
    /// invalidates every checkpoint still in flight from the previous pass.
    pub fn handwriting_generation(&self) -> u64 {
        self.inner.handwriting.lock().unwrap().generation
    }

    pub(crate) fn handwriting_usage(&self) -> Result<(u64, u64)> {
        self.active()?;
        let Some(cache) = &self.inner.cache else {
            let store = self.inner.handwriting.lock().unwrap();
            return Ok((store.index.inventory.bytes, store.memory.len() as u64));
        };
        let tx = cache.db.begin_read()?;
        let table = match tx.open_table(RECORDS) {
            Ok(table) => table,
            Err(TableError::TableDoesNotExist(_)) => return Ok((0, 0)),
            Err(error) => return Err(error.into()),
        };
        // redb counts keys and values. Exclude the fixed-width hex lookup
        // keys so the measurement matches the session-only packet sizes.
        let count = table.len()?;
        let keys = count * (KEY_BYTES * 2) as u64;
        Ok((table.stats()?.stored_bytes().saturating_sub(keys), count))
    }

    pub(crate) fn clear_handwriting(&self) -> Result<()> {
        self.active()?;
        let tx = self
            .inner
            .cache
            .as_ref()
            .map(|cache| cache.db.begin_write())
            .transpose()?;
        if let Some(tx) = &tx {
            tx.delete_table(RECORDS)?;
            tx.delete_table(OLD_SIZES)?;
        }
        // Take the redb writer before the generation lock, just as saves
        // do. A queued save cannot pass its check until this commit finishes.
        let mut store = self.inner.handwriting.lock().unwrap();
        self.active()?;
        if let Some(tx) = tx {
            tx.commit()?;
        }
        *store = Handwriting {
            generation: store.generation.wrapping_add(1),
            ..Default::default()
        };
        Ok(())
    }

    fn handwriting_key(&self, id: &str) -> Option<String> {
        self.active().ok()?;
        if !document_id(id) {
            return None;
        }
        let mut key = [0; KEY_BYTES];
        Hkdf::<Sha256>::new(Some(b"rmcsv/local/handwriting/lookup/v1"), self.key())
            .expand(id.as_bytes(), &mut key)
            .ok()?;
        Some(hex::encode(key))
    }

    pub async fn load_handwriting(&self, id: &str) -> Option<Vec<u8>> {
        let key = self.handwriting_key(id)?;
        let client = self.clone();
        let id = id.to_owned();
        tokio::task::spawn_blocking(move || {
            let inner = &client.inner;
            let packet = if let Some(cache) = &inner.cache {
                let tx = cache.db.begin_read().ok()?;
                let data = tx.open_table(RECORDS).ok()?;
                let row = data.get(key.as_str()).ok()??;
                let bytes = row.value();
                if bytes.len() > RECORD_LIMIT + crypto::OVERHEAD {
                    return None;
                }
                bytes.to_vec()
            } else {
                inner.handwriting.lock().ok()?.memory.get(&key)?.clone()
            };
            let mut packet = Zeroizing::new(packet);
            let clear = crypto::unseal(client.key(), LABEL, id.as_bytes(), &mut packet).ok()?;
            let length = clear.len();
            client.active().ok()?;
            Some(crypto::take_plaintext(packet, 0, length))
        })
        .await
        .ok()?
    }

    pub async fn save_handwriting(&self, id: &str, record: Vec<u8>, generation: u64) -> bool {
        let record = Zeroizing::new(record);
        if record.len() > RECORD_LIMIT {
            return false;
        }
        let Some(key) = self.handwriting_key(id) else {
            return false;
        };
        let client = self.clone();
        let id = id.to_owned();
        tokio::task::spawn_blocking(move || -> Result<()> {
            let packet = crypto::seal(client.key(), LABEL, id.as_bytes(), &record)?;
            drop(record);
            client.active()?;
            if let Some(cache) = &client.inner.cache {
                let tx = cache.db.begin_write()?;
                ensure!(
                    client.handwriting_generation() == generation,
                    "Index cleared"
                );
                tx.open_table(RECORDS)?
                    .insert(key.as_str(), packet.as_slice())?;
                tx.commit()?;
            } else {
                let mut store = client.inner.handwriting.lock().unwrap();
                ensure!(store.generation == generation, "Index cleared");
                ensure!(store.put(key, packet), "Temporary index full");
            }
            Ok(())
        })
        .await
        .is_ok_and(|result| result.is_ok())
    }
}
