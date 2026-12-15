//! Coordinate concurrent saves across windows. Files are staged in the
//! destination directory so committing them does not require copying bytes.
use std::{
    collections::BTreeSet,
    fs,
    io::ErrorKind,
    path::{Path, PathBuf},
    sync::Mutex,
};

use anyhow::{Context, Result, ensure};
use tempfile::NamedTempFile;

static SAVING: Mutex<BTreeSet<PathBuf>> = Mutex::new(BTreeSet::new());

#[derive(PartialEq)]
struct Version {
    device: u64,
    inode: u64,
    size: u64,
    changed: (i64, i64),
}

#[cfg(unix)]
fn version(path: &Path) -> Result<Option<Version>> {
    use std::os::unix::fs::MetadataExt;

    let info = match fs::symlink_metadata(path) {
        Ok(info) => info,
        Err(e) if e.kind() == ErrorKind::NotFound => return Ok(None),
        Err(e) => return Err(e.into()),
    };
    ensure!(info.is_file(), "Choose a regular file.");
    Ok(Some(Version {
        device: info.dev(),
        inode: info.ino(),
        size: info.len(),
        changed: (info.ctime(), info.ctime_nsec()),
    }))
}

#[cfg(windows)]
fn version(path: &Path) -> Result<Option<Version>> {
    use std::os::windows::{fs::OpenOptionsExt, io::AsRawHandle};
    use windows_sys::Win32::Storage::FileSystem::{
        BY_HANDLE_FILE_INFORMATION, FILE_FLAG_OPEN_REPARSE_POINT, FILE_READ_ATTRIBUTES,
        GetFileInformationByHandle,
    };

    let file = match fs::OpenOptions::new()
        .access_mode(FILE_READ_ATTRIBUTES)
        .custom_flags(FILE_FLAG_OPEN_REPARSE_POINT)
        .open(path)
    {
        Ok(file) => file,
        Err(e) if e.kind() == ErrorKind::NotFound => return Ok(None),
        Err(e) => return Err(e.into()),
    };
    ensure!(file.metadata()?.is_file(), "Choose a regular file.");
    let mut info = BY_HANDLE_FILE_INFORMATION::default();
    // SAFETY: The file stays open throughout the call and Windows writes
    // the identity, size and timestamp into the supplied struct.
    if unsafe { GetFileInformationByHandle(file.as_raw_handle(), &mut info) } == 0 {
        return Err(std::io::Error::last_os_error().into());
    }
    Ok(Some(Version {
        device: info.dwVolumeSerialNumber.into(),
        inode: (u64::from(info.nFileIndexHigh) << 32) | u64::from(info.nFileIndexLow),
        size: (u64::from(info.nFileSizeHigh) << 32) | u64::from(info.nFileSizeLow),
        changed: (
            info.ftLastWriteTime.dwHighDateTime.into(),
            info.ftLastWriteTime.dwLowDateTime.into(),
        ),
    }))
}

pub(super) struct Destination {
    path: PathBuf,
    original: Option<Version>,
}

impl Destination {
    pub(super) fn reserve(path: &Path) -> Result<Self> {
        let parent = path
            .parent()
            .context("Missing export folder")?
            .canonicalize()?;
        let path = parent.join(path.file_name().context("Missing filename")?);
        let original = version(&path)?;
        ensure!(
            SAVING.lock().unwrap().insert(path.clone()),
            "Another window is saving this file. Choose a different name."
        );
        Ok(Self { path, original })
    }

    pub(super) fn stage(&self) -> Result<NamedTempFile> {
        Ok(NamedTempFile::new_in(self.path.parent().unwrap())?)
    }

    pub(super) fn commit(self, temp: NamedTempFile) -> Result<()> {
        if self.original.is_some() {
            ensure!(
                version(&self.path)? == self.original,
                "The destination changed while exporting. Save again or choose a different name."
            );
            temp.persist(&self.path)?;
        } else {
            temp.persist_noclobber(&self.path).context(
                "Couldn't create the export. Choose an unused name in a writable folder.",
            )?;
        }
        Ok(())
    }
}

impl Drop for Destination {
    fn drop(&mut self) {
        SAVING.lock().unwrap().remove(&self.path);
    }
}
