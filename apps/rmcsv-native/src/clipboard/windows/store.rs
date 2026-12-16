//! Keep the same pairing directory, Windows account protection and per-tablet preferences.
use super::super::redirected;
use anyhow::{Result, ensure};
use rmcsv_core::dpapi::{self, Operation};
use serde::{Deserialize, Serialize};
use std::{
    fs::{self, File},
    io::{self, Read, Write},
    os::windows::{fs::OpenOptionsExt, io::AsRawHandle},
    path::{Path, PathBuf},
    ptr::{null, null_mut},
    sync::Mutex,
};
use tempfile::NamedTempFile;
use tokio_rustls::rustls::pki_types::{CertificateDer, PrivateKeyDer, pem::PemObject};
use windows_registry::CURRENT_USER;
use windows_sys::Win32::{
    Foundation::{CloseHandle, LocalFree},
    Security::{Authorization::*, *},
    Storage::FileSystem::*,
    System::Threading::{GetCurrentProcess, OpenProcessToken},
};
use zeroize::Zeroizing;

const SETTINGS: &str = r"Software\rmcsv\Clipboard";
const PURPOSE: &[u8] = b"rmcsv/desktop-identity/v1";
const MAGIC: &[u8] = b"rmcsv/desktop-identity/v1\0";
static IDENTITY_LOCK: Mutex<()> = Mutex::new(());

pub(super) fn read(name: &str) -> Option<String> {
    CURRENT_USER.open(SETTINGS).ok()?.get_string(name).ok()
}

pub(super) fn save(name: &str, value: &str) -> Result<()> {
    CURRENT_USER.create(SETTINGS)?.set_string(name, value)?;
    Ok(())
}

#[derive(Clone, Serialize, Deserialize)]
#[serde(rename_all = "PascalCase")]
pub(super) struct Peer {
    pub host: String,
    pub pin: String,
    pub manual_host: Option<String>,
}

impl Peer {
    pub fn address(&self) -> &str {
        self.manual_host.as_deref().unwrap_or(&self.host)
    }

    pub fn get(&self, field: &str) -> Option<String> {
        read(&format!("{field}-{}", self.pin))
    }

    pub fn set(&self, field: &str, value: &str) -> Result<()> {
        save(&format!("{field}-{}", self.pin), value)
    }

    pub fn reset(&self) -> Result<()> {
        for field in ["Automatic", "DisableAuto", "Pause"] {
            self.set(field, "")?;
        }
        Ok(())
    }
}

pub(super) fn valid_host(host: &str) -> bool {
    if host.is_empty() || host.len() > 253 {
        return false;
    }
    if host.contains(':') {
        return format!("[{host}]:48723")
            .parse::<std::net::SocketAddrV6>()
            .is_ok();
    }
    host.as_bytes()[0].is_ascii_alphanumeric()
        && host
            .bytes()
            .all(|c| c.is_ascii_alphanumeric() || matches!(c, b'.' | b'-' | b'_'))
}

#[derive(Clone)]
pub(super) struct Store {
    pub dir: PathBuf,
    pub peers: Vec<Peer>,
}

impl Store {
    pub fn load() -> Result<Self> {
        let mut dir =
            dirs::data_local_dir().ok_or_else(|| io::Error::from(io::ErrorKind::NotFound))?;
        for name in ["rmcsv", "clipboard", "pairing"] {
            dir.push(name);
            fs::create_dir_all(&dir)?;
            let meta = dir.symlink_metadata()?;
            ensure!(meta.is_dir() && !redirected(&meta));
            if name != "rmcsv" {
                restrict(&dir)?;
            }
        }
        let peers: Vec<Peer> = match read_file(&dir.join("devices.json"), 1 << 20)? {
            Some(raw) => serde_json::from_slice(&raw)?,
            None => Vec::new(),
        };
        let mut pins = std::collections::HashSet::new();
        for peer in &peers {
            ensure!(
                valid_host(&peer.host)
                    && peer.manual_host.as_deref().is_none_or(valid_host)
                    && peer.pin.len() == 64
                    && peer
                        .pin
                        .bytes()
                        .all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f'))
                    && pins.insert(&peer.pin)
            );
        }
        Ok(Self { dir, peers })
    }

    pub fn stage(&self) -> Result<NamedTempFile> {
        let mut file = NamedTempFile::new_in(&self.dir)?;
        serde_json::to_writer(&mut file, &self.peers)?;
        file.as_file().sync_all()?;
        Ok(file)
    }

    pub fn commit(&self, file: NamedTempFile) -> Result<()> {
        file.persist(self.dir.join("devices.json"))?;
        Ok(())
    }
}

fn read_file(path: &Path, limit: u64) -> Result<Option<Zeroizing<Vec<u8>>>> {
    let mut file = match File::options()
        .read(true)
        .custom_flags(FILE_FLAG_OPEN_REPARSE_POINT)
        .open(path)
    {
        Err(e) if e.kind() == io::ErrorKind::NotFound => return Ok(None),
        other => other?,
    };
    let meta = file.metadata()?;
    ensure!(meta.is_file() && !redirected(&meta) && (1..=limit).contains(&meta.len()));
    let mut data = Zeroizing::new(vec![0; meta.len() as usize]);
    file.read_exact(&mut data)?;
    Ok(Some(data))
}

pub(super) fn identity(
    dir: &Path,
    create: bool,
) -> Result<(CertificateDer<'static>, PrivateKeyDer<'static>)> {
    let _lock = IDENTITY_LOCK
        .lock()
        .map_err(|_| io::Error::other("Clipboard store unavailable"))?;
    let path = dir.join("identity.pem");
    let previous = read_file(&path, 64 << 10)?;
    let mut publish = true;
    let pem = match previous.as_deref() {
        Some(raw) if raw.starts_with(MAGIC) => {
            publish = false;
            dpapi::credential(Operation::Unprotect, &raw[MAGIC.len()..], Some(PURPOSE))?
        }
        Some(raw) if raw.starts_with(b"-----BEGIN CERTIFICATE-----") => Zeroizing::new(raw.clone()),
        None if create => {
            let key = rcgen::KeyPair::generate_for(&rcgen::PKCS_ECDSA_P256_SHA256)?;
            let cert = rcgen::CertificateParams::default().self_signed(&key)?;
            let key = Zeroizing::new(key.serialize_pem());
            let mut pem = Zeroizing::new(cert.pem().into_bytes());
            pem.extend_from_slice(key.as_bytes());
            pem
        }
        _ => anyhow::bail!("Clipboard identity unavailable"),
    };
    ensure!(pem.len() <= 16 << 10);
    let cert = CertificateDer::from_pem_slice(&pem)?;
    let key = PrivateKeyDer::from_pem_slice(&pem)?;
    if publish {
        use tokio_rustls::rustls::sign::CertifiedKey;
        CertifiedKey::from_der(
            vec![cert.clone()],
            key.clone_key(),
            &super::transport::PROVIDER,
        )?
        .keys_match()?;
        let sealed = dpapi::credential(Operation::Protect, &pem, Some(PURPOSE))?;
        ensure!(dpapi::credential(Operation::Unprotect, &sealed, Some(PURPOSE))? == pem);
        let mut temp = NamedTempFile::new_in(dir)?;
        temp.write_all(MAGIC)?;
        temp.write_all(&sealed)?;
        temp.as_file().sync_all()?;
        if previous.is_some() {
            temp.persist(path)?;
        } else {
            temp.persist_noclobber(path)?;
        }
    }
    Ok((cert, key))
}

// Only the current Windows account may read or change pairing files. Apply
// the inherited ACL through a handle so we cannot follow a directory junction.
fn restrict(dir: &Path) -> Result<()> {
    let file = File::options()
        .access_mode(READ_CONTROL | WRITE_DAC | FILE_READ_ATTRIBUTES)
        .custom_flags(FILE_FLAG_BACKUP_SEMANTICS | FILE_FLAG_OPEN_REPARSE_POINT)
        .open(dir)?;
    let meta = file.metadata()?;
    ensure!(meta.is_dir() && !redirected(&meta));
    let handle = file.as_raw_handle();
    // SAFETY: aligned storage holds a TOKEN_USER and its maximum-size SID.
    // Owner and ACL pointers are used only while their OS allocations are live.
    unsafe {
        let mut token = null_mut();
        ensure!(OpenProcessToken(GetCurrentProcess(), TOKEN_QUERY, &mut token) != 0);
        let mut data = [0usize; 32];
        let mut size = 0;
        let ok = GetTokenInformation(
            token,
            TokenUser,
            data.as_mut_ptr().cast(),
            size_of_val(&data) as u32,
            &mut size,
        );
        CloseHandle(token);
        ensure!(ok != 0);
        let sid = (*data.as_ptr().cast::<TOKEN_USER>()).User.Sid;
        let (mut owner, mut sd) = (null_mut(), null_mut());
        ensure!(
            GetSecurityInfo(
                handle,
                SE_FILE_OBJECT,
                OWNER_SECURITY_INFORMATION,
                &mut owner,
                null_mut(),
                null_mut(),
                null_mut(),
                &mut sd
            ) == 0
        );
        let ours = !owner.is_null() && EqualSid(owner, sid) != 0;
        LocalFree(sd);
        ensure!(ours);
        let mut entry = EXPLICIT_ACCESS_W {
            grfAccessPermissions: FILE_ALL_ACCESS,
            grfAccessMode: SET_ACCESS,
            grfInheritance: SUB_CONTAINERS_AND_OBJECTS_INHERIT,
            ..Default::default()
        };
        BuildTrusteeWithSidW(&mut entry.Trustee, sid);
        let mut acl = null_mut();
        ensure!(SetEntriesInAclW(1, &entry, null(), &mut acl) == 0 && !acl.is_null());
        let status = SetSecurityInfo(
            handle,
            SE_FILE_OBJECT,
            DACL_SECURITY_INFORMATION | PROTECTED_DACL_SECURITY_INFORMATION,
            null_mut(),
            null_mut(),
            acl,
            null(),
        );
        LocalFree(acl.cast());
        ensure!(status == 0);
    }
    Ok(())
}
