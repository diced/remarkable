use std::path::PathBuf;

use aes_gcm::{
    Aes256Gcm, KeyInit, Nonce,
    aead::{Aead, Payload},
};
use anyhow::{Context, Result, anyhow, ensure};
use base64::{Engine, engine::general_purpose::STANDARD};
use serde::{Deserialize, Serialize};
use url::{Host, Url};
use zeroize::{Zeroize, Zeroizing};

use super::{
    Client, cache,
    crypto::{Access, Grant, Head, valid_id},
    transport::{self, login_record},
};

pub(super) fn server_url(raw: &str) -> Result<String> {
    let url = Url::parse(raw.trim()).context("Enter your notebook server's HTTPS address.")?;
    let local = match url.host() {
        Some(Host::Domain("localhost")) => true,
        Some(Host::Ipv4(ip)) => ip.is_loopback(),
        Some(Host::Ipv6(ip)) => ip.is_loopback(),
        _ => false,
    };
    ensure!(
        !raw.contains(['?', '#', '\\'])
            && url.has_host()
            && url.username().is_empty()
            && url.password().is_none()
            && (url.scheme() == "https" || (url.scheme() == "http" && local)),
        "Enter an HTTPS server address, or use HTTP on localhost."
    );
    Ok(url.as_str().trim_end_matches('/').to_owned())
}

// Only the locally approved reader and its signed checkpoint are remembered.
// The password and its scrypt output never enter the persistent record.
#[derive(Serialize, Deserialize)]
pub(super) struct Reader {
    pub server: String,
    pub username: String,
    pub vault: String,
    seed: String,
    grant: Grant,
    pub checkpoint: Head,
}

impl Drop for Reader {
    fn drop(&mut self) {
        self.seed.zeroize();
    }
}

impl Reader {
    pub(super) fn verify(&self) -> Result<Access> {
        ensure!(
            server_url(&self.server)? == self.server,
            "Invalid saved server address."
        );
        let seed = Zeroizing::new(STANDARD.decode(&self.seed)?);
        let access = self.grant.open(&seed, &self.vault, &self.server)?;
        self.checkpoint.verified_id(&self.vault)?;
        ensure!(
            self.checkpoint.sequence > access.first.sequence
                || self.checkpoint.signature == access.first.signature,
            "Invalid saved checkpoint."
        );
        Ok(access)
    }
}

#[derive(Deserialize)]
struct Account {
    vault: String,
}
#[derive(Deserialize)]
struct BoxRecord {
    version: u8,
    sealed: String,
}
#[derive(Deserialize)]
struct Login {
    grant: Grant,
    seed: String,
}

struct Enrollment {
    reader: Reader,
    access: Access,
}

impl Enrollment {
    fn open(server: String, username: String, vault: String, login: Login) -> Result<Self> {
        let mut seed = Zeroizing::new(login.seed);
        let bytes = Zeroizing::new(STANDARD.decode(&*seed)?);
        let access = login.grant.open(&bytes, &vault, &server)?;
        let reader = Reader {
            server,
            username,
            vault,
            seed: std::mem::take(&mut *seed),
            grant: login.grant,
            checkpoint: access.first.clone(),
        };
        Ok(Self { reader, access })
    }
}

async fn password_reader(
    http: &reqwest::Client,
    server: String,
    username: String,
    password: Zeroizing<String>,
) -> Result<Enrollment> {
    let valid = |b: u8| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b'-');
    ensure!(
        (3..=64).contains(&username.len())
            && username.bytes().all(valid)
            && username.as_bytes()[0].is_ascii_alphanumeric()
            && username.as_bytes()[username.len() - 1].is_ascii_alphanumeric()
            && (1..=512).contains(&password.len()),
        "Check your username and password."
    );
    let account = super::crypto::digest(format!("rmcsv/account/v1\0{username}").as_bytes());
    let Account { vault } =
        login_record(http.get(format!("{server}/v2/accounts/{account}")), 1024).await?;
    ensure!(valid_id(&vault), "Invalid notebook account.");
    let salt = format!("rmcsv/phrase/v1\0{vault}");
    let binding = salt.clone();
    let keys = tokio::task::spawn_blocking(move || -> Result<_> {
        let params =
            scrypt::Params::new(17, 8, 1, 64).map_err(|_| anyhow!("Invalid password settings."))?;
        let mut secret = Zeroizing::new([0; 64]);
        scrypt::scrypt(
            password.as_bytes(),
            salt.as_bytes(),
            &params,
            &mut secret[..],
        )
        .map_err(|_| anyhow!("Could not unlock the reader."))?;
        Ok(secret)
    })
    .await??;
    let token = Zeroizing::new(hex::encode(&keys[32..]));
    let record: BoxRecord = login_record(
        http.get(format!("{server}/v2/vaults/{vault}/passphrase"))
            .bearer_auth(token.as_str()),
        128 << 10,
    )
    .await?;
    let sealed = STANDARD.decode(record.sealed)?;
    ensure!(
        record.version == 1 && sealed.len() >= 28,
        "Invalid encrypted login."
    );
    let cipher =
        Aes256Gcm::new_from_slice(&keys[..32]).map_err(|_| anyhow!("Invalid reader key."))?;
    let plaintext = Zeroizing::new(
        cipher
            .decrypt(
                Nonce::from_slice(&sealed[..12]),
                Payload {
                    msg: &sealed[12..],
                    aad: binding.as_bytes(),
                },
            )
            .map_err(|_| anyhow!("The password could not unlock this account."))?,
    );
    Enrollment::open(server, username, vault, transport::decode(&plaintext)?)
}

impl Client {
    pub async fn login(
        state_dir: PathBuf,
        url: String,
        username: String,
        password: impl Into<Zeroizing<String>>,
        remember: bool,
    ) -> Result<Self> {
        let secret = password.into();
        let server = server_url(&url)?;
        let http = transport::http()?;
        let username = username.trim_matches(' ').to_ascii_lowercase();
        let Enrollment { reader, access } =
            password_reader(&http, server, username, secret).await?;
        let previous = cache::load_reader(&state_dir)?;
        if let Some(old) = &previous {
            ensure!(
                old.server == reader.server && old.vault == reader.vault,
                "Sign out of your current library before changing accounts."
            );
            let trusted = old.verify()?;
            ensure!(
                access.epoch > trusted.epoch
                    || (access.epoch == trusted.epoch && access.key == trusted.key),
                "The new approval conflicts with the last trusted key."
            );
        }
        let client = Self::new(http, state_dir, reader, access, remember).await?;
        let grant = &client.inner.access.first;
        let mut checkpoint = grant;
        if let Some(old) = &previous {
            let (later, earlier) = if old.checkpoint.sequence > grant.sequence {
                (&old.checkpoint, grant)
            } else {
                (grant, &old.checkpoint)
            };
            client
                .prove_lineage(
                    later,
                    earlier.sequence,
                    &earlier.verified_id(client.vault_id())?,
                )
                .await?;
            checkpoint = later;
        }
        let mut state = client.inner.session.lock().await;
        state.reader.checkpoint = checkpoint.clone();
        if remember {
            cache::save_reader(&client.inner.dir, &state.reader)?;
        }
        drop(state);
        if !remember {
            // The user may have chosen a one-time sign-in after a failed
            // resume. Forget the previous cache only after verifying lineage.
            Self::forget(client.inner.dir.clone()).await?;
        }
        Ok(client)
    }

    /// Borrow the app's approved reader without opening its object cache
    /// or advancing its saved checkpoint from another process.
    pub async fn resume_for_share(state_dir: PathBuf) -> Result<Option<Self>> {
        Self::resume_with_cache(state_dir, false).await
    }

    /// Recheck the account at confirmation time. A share sheet may have
    /// remained open across a sign-out or a newer verified app refresh.
    pub async fn check_shared_reader(&self) -> Result<()> {
        let message = "The saved account changed. Close this share and try again.";
        let saved = cache::load_reader(&self.inner.dir)?.context(message)?;
        let access = saved.verify()?;
        let state = self.inner.session.lock().await;
        let reader = &state.reader;
        ensure!(
            saved.server == reader.server
                && saved.vault == reader.vault
                && saved.seed == reader.seed
                && access.epoch == self.inner.access.epoch
                && access.key == self.inner.access.key
                && (saved.checkpoint.sequence < reader.checkpoint.sequence
                    || saved.checkpoint.signature == reader.checkpoint.signature),
            "{message}"
        );
        Ok(())
    }

    pub async fn resume(state_dir: PathBuf) -> Result<Option<Self>> {
        Self::resume_with_cache(state_dir, true).await
    }

    async fn resume_with_cache(state_dir: PathBuf, remember: bool) -> Result<Option<Self>> {
        let Some(reader) = cache::load_reader(&state_dir)? else {
            return Ok(None);
        };
        ensure!(
            !reader.username.trim().is_empty(),
            "Sign in to rmcsv again with your username and password."
        );
        let access = reader.verify()?;
        Ok(Some(
            Self::new(transport::http()?, state_dir, reader, access, remember).await?,
        ))
    }
}
