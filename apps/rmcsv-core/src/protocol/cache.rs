mod handwriting;
mod storage;
pub(super) use handwriting::Handwriting;
pub use storage::{LocalData, StorageUsage};

use super::{auth::Reader, crypto::digest};
use anyhow::{Context, Result, ensure};
use bytes::Bytes;
use redb::{Database, ReadableDatabase, ReadableTable, TableDefinition};
use std::{
    collections::{BTreeSet, HashMap, HashSet},
    fs::{self, OpenOptions},
    path::Path,
    sync::{Arc, Mutex},
};
use zeroize::Zeroizing;

#[cfg(any(windows, target_os = "macos"))]
use std::io::{Read, Write};

#[cfg(unix)]
use std::os::unix::fs::{DirBuilderExt, OpenOptionsExt, PermissionsExt};
#[cfg(windows)]
use std::os::windows::fs::{MetadataExt, OpenOptionsExt};
#[cfg(windows)]
use windows_sys::Win32::Storage::FileSystem::{
    FILE_ATTRIBUTE_REPARSE_POINT, FILE_FLAG_OPEN_REPARSE_POINT,
};

#[cfg(target_os = "macos")]
const READER: &str = "reader.sealed";
#[cfg(target_os = "macos")]
const PREVIOUS_READER: &str = "reader.json";
#[cfg(windows)]
const READER: &str = "reader.dpapi";
const CACHE: &str = "objects.redb";
pub(super) const BUDGET: u64 = 512 << 20;
const OBJECTS: TableDefinition<&str, &[u8]> = TableDefinition::new("ciphertext");
const SIZES: TableDefinition<&str, (u64, u64)> = TableDefinition::new("size_and_age");

pub(super) fn private_directory(dir: &Path) -> Result<()> {
    let mut builder = fs::DirBuilder::new();
    #[cfg(unix)]
    builder.mode(0o700);
    builder.recursive(true).create(dir)?;
    let meta = dir.symlink_metadata()?;
    ensure!(
        meta.is_dir(),
        "The reader needs a private storage directory."
    );
    #[cfg(unix)]
    if meta.permissions().mode() & 0o077 != 0 {
        fs::set_permissions(dir, fs::Permissions::from_mode(0o700))?;
    }
    // Inherit the user's LocalAppData permissions. Reject junctions that
    // would redirect the reader and cache to another location.
    #[cfg(windows)]
    ensure!(
        meta.file_attributes() & FILE_ATTRIBUTE_REPARSE_POINT == 0,
        "Choose a local directory for reader storage."
    );
    Ok(())
}

fn private_options() -> OpenOptions {
    let mut options = OpenOptions::new();
    #[cfg(unix)]
    options.mode(0o600);
    #[cfg(windows)]
    options.custom_flags(FILE_FLAG_OPEN_REPARSE_POINT);
    options
}

fn private_file(meta: &fs::Metadata) -> bool {
    #[cfg(unix)]
    let private = meta.permissions().mode() & 0o077 == 0;
    #[cfg(windows)]
    let private = meta.file_attributes() & FILE_ATTRIBUTE_REPARSE_POINT == 0;
    meta.is_file() && private
}

#[cfg(any(windows, target_os = "macos"))]
enum ReaderOperation {
    Protect,
    Unprotect,
}

#[cfg(windows)]
fn reader_credential(operation: ReaderOperation, data: &[u8]) -> Result<Zeroizing<Vec<u8>>> {
    use std::ptr::{null, null_mut};
    use windows_sys::Win32::{
        Foundation::LocalFree,
        Security::Cryptography::{
            CRYPT_INTEGER_BLOB, CRYPTPROTECT_UI_FORBIDDEN, CryptProtectData, CryptUnprotectData,
        },
    };
    use zeroize::Zeroize;

    let input = CRYPT_INTEGER_BLOB {
        cbData: data.len().try_into()?,
        pbData: data.as_ptr().cast_mut(),
    };
    let mut output = CRYPT_INTEGER_BLOB::default();
    // SAFETY: DPAPI borrows input for this synchronous call. Use the
    // signed-in Windows user and never request a credential prompt.
    let ok = unsafe {
        match operation {
            ReaderOperation::Protect => CryptProtectData(
                &input,
                null(),
                null(),
                null(),
                null(),
                CRYPTPROTECT_UI_FORBIDDEN,
                &mut output,
            ),
            ReaderOperation::Unprotect => CryptUnprotectData(
                &input,
                null_mut(),
                null(),
                null(),
                null(),
                CRYPTPROTECT_UI_FORBIDDEN,
                &mut output,
            ),
        }
    };
    if ok == 0 {
        return Err(std::io::Error::last_os_error())
            .context("Could not access the saved reader for this Windows account.");
    }
    ensure!(
        !output.pbData.is_null(),
        "Windows returned an empty reader."
    );
    // SAFETY: DPAPI allocated this buffer and reported its byte length.
    // Clear both copies of sensitive data, including the OS allocation.
    unsafe {
        let bytes = std::slice::from_raw_parts_mut(output.pbData, output.cbData as usize);
        let result = Zeroizing::new(bytes.to_vec());
        bytes.zeroize();
        LocalFree(output.pbData.cast());
        Ok(result)
    }
}

#[cfg(target_os = "macos")]
fn reader_credential(operation: ReaderOperation, data: &[u8]) -> Result<Zeroizing<Vec<u8>>> {
    unsafe extern "C" {
        fn rmcsv_credential(
            purpose: i32,
            sealing: i32,
            input: *const u8,
            length: i32,
            output: *mut u8,
            capacity: i32,
        ) -> i32;
    }
    const READER_PURPOSE: i32 = 1;
    let sealing = matches!(operation, ReaderOperation::Protect);
    // Leave space for the encrypted key representation and authenticated envelope.
    let capacity = if sealing {
        data.len() + 8192
    } else {
        data.len()
    };
    let mut result = Zeroizing::new(vec![0u8; capacity]);
    // SAFETY: Credentials.swift borrows these disjoint buffers synchronously.
    // It bounds the output and returns zero if the enclave is unavailable.
    let count = unsafe {
        rmcsv_credential(
            READER_PURPOSE,
            sealing.into(),
            data.as_ptr(),
            data.len().try_into()?,
            result.as_mut_ptr(),
            result.len().try_into()?,
        )
    };
    ensure!(
        count > 0 && count as usize <= result.len(),
        "Could not access this Mac’s saved sign-in. Unlock this Mac and try again."
    );
    result.truncate(count as usize);
    Ok(result)
}

#[cfg(any(windows, target_os = "macos"))]
fn read_private(path: &Path) -> Result<Zeroizing<Vec<u8>>> {
    const LIMIT: u64 = 264 << 10;
    let meta = path.symlink_metadata()?;
    ensure!(
        private_file(&meta) && meta.len() <= LIMIT,
        "Saved reader data is not private or has an invalid size."
    );
    let mut file = private_options().read(true).open(path)?;
    let opened = file.metadata()?;
    ensure!(
        private_file(&opened) && opened.len() == meta.len(),
        "Saved reader data changed while opening it."
    );
    #[cfg(target_os = "macos")]
    {
        use std::os::unix::fs::MetadataExt;
        ensure!(
            (meta.dev(), meta.ino()) == (opened.dev(), opened.ino()),
            "Saved reader file changed while opening it."
        );
    }
    let mut bytes = Zeroizing::new(vec![0; opened.len() as usize]);
    file.read_exact(&mut bytes)?;
    Ok(bytes)
}

#[cfg(any(windows, target_os = "macos"))]
pub(super) fn load_reader(dir: &Path) -> Result<Option<Reader>> {
    let path = dir.join(READER);
    private_directory(dir)?;
    if path.try_exists()? {
        let bytes = read_private(&path)?;
        let raw = reader_credential(ReaderOperation::Unprotect, &bytes)?;
        let reader: Reader =
            serde_json::from_slice(&raw).context("Could not load the saved reader.")?;
        // A crash between renaming the protected file and removing its predecessor
        // must never cause a fallback to an older checkpoint.
        #[cfg(target_os = "macos")]
        if dir.join(PREVIOUS_READER).try_exists()? {
            reader.verify()?;
            remove_if_present(&dir.join(PREVIOUS_READER))?;
        }
        return Ok(Some(reader));
    }
    #[cfg(target_os = "macos")]
    {
        let previous = dir.join(PREVIOUS_READER);
        if previous.try_exists()? {
            let raw = read_private(&previous)?;
            let reader: Reader =
                serde_json::from_slice(&raw).context("Could not load the saved reader.")?;
            reader.verify()?;
            let sealed = reader_credential(ReaderOperation::Protect, &raw).context(
                "Could not protect the previous sign-in. Unlock this Mac and try again, or forget the saved sign-in."
            )?;
            let restored = reader_credential(ReaderOperation::Unprotect, &sealed)?;
            ensure!(restored == raw, "Could not verify the protected sign-in.");
            write_protected_reader(dir, &sealed)?;
            remove_if_present(&previous)?;
            return Ok(Some(reader));
        }
    }
    Ok(None)
}

#[cfg(any(windows, target_os = "macos"))]
pub(super) fn save_reader(dir: &Path, reader: &Reader) -> Result<()> {
    let raw = Zeroizing::new(serde_json::to_vec(reader)?);
    ensure!(raw.len() <= 256 << 10, "Saved reader data is too large.");
    let sealed = reader_credential(ReaderOperation::Protect, &raw)?;
    write_protected_reader(dir, &sealed)
}

#[cfg(any(windows, target_os = "macos"))]
fn write_protected_reader(dir: &Path, sealed: &[u8]) -> Result<()> {
    ensure!(sealed.len() <= 264 << 10, "Saved reader data is too large.");
    let path = dir.join(READER);
    let tmp = dir.join(format!(".reader-{}", uuid::Uuid::new_v4()));
    let mut file = private_options().write(true).create_new(true).open(&tmp)?;
    let save = || -> Result<()> {
        file.write_all(sealed)?;
        file.sync_all()?;
        drop(file);
        fs::rename(&tmp, path)?;
        #[cfg(unix)]
        fs::File::open(dir)?.sync_all()?;
        Ok(())
    };
    let result = save();
    if result.is_err() {
        let _ = fs::remove_file(tmp);
    }
    result
}

fn remove_if_present(path: &Path) -> Result<()> {
    match fs::remove_file(path) {
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(()),
        other => Ok(other?),
    }
}

#[cfg(any(windows, target_os = "macos"))]
pub(super) fn remove_reader(dir: &Path) -> Result<()> {
    #[cfg(target_os = "macos")]
    remove_if_present(&dir.join(PREVIOUS_READER))?;
    remove_if_present(&dir.join(READER))
}

#[cfg(not(any(windows, target_os = "macos", target_os = "ios")))]
pub(super) fn load_reader(_: &Path) -> Result<Option<Reader>> {
    Ok(None)
}

#[cfg(not(any(windows, target_os = "macos", target_os = "ios")))]
pub(super) fn save_reader(_: &Path, _: &Reader) -> Result<()> {
    anyhow::bail!("Protected sign-in is unavailable on this platform.")
}

#[cfg(not(any(windows, target_os = "macos", target_os = "ios")))]
pub(super) fn remove_reader(_: &Path) -> Result<()> {
    Ok(())
}

// Swift implements these operations with a device-only, non-synchronizing
// Keychain item. All pointers are borrowed only during the synchronous call.
#[cfg(target_os = "ios")]
unsafe extern "C" {
    fn rmcsv_reader_read(dest: *mut u8, capacity: usize) -> isize;
    fn rmcsv_reader_write(bytes: *const u8, size: usize) -> bool;
    fn rmcsv_reader_delete() -> bool;
}

#[cfg(target_os = "ios")]
pub(super) fn load_reader(_: &Path) -> Result<Option<Reader>> {
    let mut data = Zeroizing::new(vec![0u8; 256 << 10]);
    let n = unsafe { rmcsv_reader_read(data.as_mut_ptr(), data.len()) };
    if n == 0 {
        return Ok(None);
    }
    ensure!(
        n > 0 && n as usize <= data.len(),
        "Could not unlock the saved reader. Unlock your iPhone and try again."
    );
    Ok(Some(
        serde_json::from_slice(&data[..n as usize]).context("Invalid saved reader.")?,
    ))
}
#[cfg(target_os = "ios")]
pub(super) fn save_reader(_: &Path, reader: &Reader) -> Result<()> {
    let data = Zeroizing::new(serde_json::to_vec(reader)?);
    ensure!(
        data.len() <= 256 << 10 && unsafe { rmcsv_reader_write(data.as_ptr(), data.len()) },
        "Could not save this reader in Keychain."
    );
    Ok(())
}
#[cfg(target_os = "ios")]
pub(super) fn remove_reader(_: &Path) -> Result<()> {
    ensure!(
        unsafe { rmcsv_reader_delete() },
        "Could not remove the reader from Keychain."
    );
    Ok(())
}

pub(super) fn forget(dir: &Path) -> Result<()> {
    #[cfg(any(windows, target_os = "macos"))]
    private_directory(dir)?;
    remove_reader(dir)?;
    let cache = remove_if_present(&dir.join(CACHE));
    let settings = remove_if_present(&dir.join("view.json"));
    cache.and(settings)
}

// An inventory only needs membership and the byte count at the same commit.
// Cache hits update recency in place. Only inserts and evictions overlapping
// an inventory scan need to copy the set of shared object IDs.
#[derive(Clone, Default)]
pub(super) struct Inventory {
    pub bytes: u64,
    ids: Arc<HashSet<Arc<str>>>,
}

impl Inventory {
    pub fn contains(&self, id: &str) -> bool {
        self.ids.contains(id)
    }
}

#[derive(Default)]
struct Index {
    inventory: Inventory,
    clock: u64,
    sizes: HashMap<Arc<str>, (u64, u64)>,
    recent: BTreeSet<(u64, Arc<str>)>,
    pinned: Arc<HashSet<String>>,
}

impl Index {
    fn remove(&mut self, id: &str) {
        if let Some((key, (size, last))) = self.sizes.remove_entry(id) {
            self.recent.remove(&(last, key));
            self.inventory.bytes -= size;
            Arc::make_mut(&mut self.inventory.ids).remove(id);
        }
    }

    fn insert(&mut self, id: &str, size: u64, age: u64) {
        self.clock = self.clock.max(age);
        let key = if let Some((key, (old_size, old_age))) = self.sizes.remove_entry(id) {
            self.inventory.bytes -= old_size;
            self.recent.remove(&(old_age, key.clone()));
            key
        } else {
            let key: Arc<str> = Arc::from(id);
            Arc::make_mut(&mut self.inventory.ids).insert(key.clone());
            key
        };
        self.inventory.bytes += size;
        self.sizes.insert(key.clone(), (size, age));
        self.recent.insert((age, key));
    }
}

pub(super) struct Cache {
    db: Database,
    index: Mutex<Index>,
    writer: Mutex<()>,
    changes: tokio::sync::watch::Sender<()>,
}

impl Cache {
    pub fn new(dir: &Path) -> Result<Self> {
        let path = dir.join(CACHE);
        if let Ok(meta) = path.symlink_metadata() {
            ensure!(private_file(&meta), "The library cache must be private.");
        }
        let file = private_options()
            .read(true)
            .write(true)
            .create(true)
            .truncate(false)
            .open(path)?;
        let db = Database::builder()
            .set_cache_size(16 << 20)
            .create_file(file)?;
        let mut index = Index::default();
        let tx = db.begin_write()?;
        tx.open_table(OBJECTS)?;
        for row in tx.open_table(SIZES)?.iter()? {
            let (key, value) = row?;
            let (size, age) = value.value();
            index.insert(key.value(), size, age);
        }
        tx.commit()?;
        Ok(Self {
            db,
            index: Mutex::new(index),
            writer: Mutex::new(()),
            changes: tokio::sync::watch::channel(()).0,
        })
    }

    pub fn pin(&self, ids: Arc<HashSet<String>>) {
        let _writer = self.writer.lock().unwrap();
        self.index.lock().unwrap().pinned = ids;
    }

    pub fn contains(&self, id: &str) -> bool {
        self.index.lock().unwrap().inventory.contains(id)
    }

    pub fn inventory(&self) -> Inventory {
        self.index.lock().unwrap().inventory.clone()
    }

    pub fn subscribe(&self) -> tokio::sync::watch::Receiver<()> {
        self.changes.subscribe()
    }

    pub fn get(&self, id: &str) -> Option<Vec<u8>> {
        let entry = *self.index.lock().ok()?.sizes.get(id)?;
        let bytes = {
            let tx = self.db.begin_read().ok()?;
            let table = tx.open_table(OBJECTS).ok()?;
            table.get(id).ok()?.and_then(|value| {
                let data = value.value();
                (data.len() as u64 == entry.0 && digest(data) == id).then(|| data.to_vec())
            })
        };
        let Some(bytes) = bytes else {
            // An I/O error is a cache miss. Only invalidate on confirmed
            // absence or mismatch, after dropping the read transaction.
            let _ = self.invalidate(id, entry);
            return None;
        };
        let mut index = self.index.lock().ok()?;
        if index.sizes.get(id) == Some(&entry) {
            let age = index.clock + 1;
            index.insert(id, entry.0, age);
        }
        Some(bytes)
    }

    fn invalidate(&self, id: &str, entry: (u64, u64)) -> Result<()> {
        let _writer = self.writer.lock().unwrap();
        // A concurrent download may already have repaired this object.
        if self.index.lock().unwrap().sizes.get(id) != Some(&entry) {
            return Ok(());
        }
        let tx = self.db.begin_write()?;
        tx.open_table(OBJECTS)?.remove(id)?;
        tx.open_table(SIZES)?.remove(id)?;
        tx.commit()?;
        self.index.lock().unwrap().remove(id);
        self.changes.send_replace(());
        Ok(())
    }

    pub fn put(&self, objects: &HashMap<String, Bytes>) -> Result<()> {
        // Serialize writers through both the commit and index update. Reads
        // can proceed while redb copies the new ciphertext and syncs to disk.
        let _writer = self.writer.lock().unwrap();
        let index = self.index.lock().unwrap();
        let mut total = index.inventory.bytes;
        let mut age = index.clock;
        let mut removed = Vec::new();
        for (id, bytes) in objects {
            total += bytes.len() as u64;
            if let Some((size, _)) = index.sizes.get(id.as_str()) {
                total -= size;
            }
        }
        for (_, id) in &index.recent {
            if total <= BUDGET {
                break;
            }
            if index.pinned.contains(id.as_ref()) || objects.contains_key(id.as_ref()) {
                continue;
            }
            total -= index.sizes[id].0;
            removed.push(id.clone());
        }
        ensure!(total <= BUDGET, "The offline library is full.");
        drop(index);

        let tx = self.db.begin_write()?;
        {
            let mut data = tx.open_table(OBJECTS)?;
            let mut sizes = tx.open_table(SIZES)?;
            for id in &removed {
                data.remove(id.as_ref())?;
                sizes.remove(id.as_ref())?;
            }
            for (id, bytes) in objects {
                age += 1;
                data.insert(id.as_str(), bytes.as_ref())?;
                sizes.insert(id.as_str(), (bytes.len() as u64, age))?;
            }
        }
        tx.commit()?;
        let mut index = self.index.lock().unwrap();
        for id in removed {
            index.remove(&id);
        }
        for (id, bytes) in objects {
            let next = index.clock + 1;
            index.insert(id, bytes.len() as u64, next);
        }
        drop(index);
        self.changes.send_replace(());
        Ok(())
    }
}
