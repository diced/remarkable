use aes_gcm::{Aes256Gcm, KeyInit, Nonce, Tag, aead::AeadInPlace};
use anyhow::{Context, Result, anyhow, ensure};
use base64::{Engine, engine::general_purpose::STANDARD};
use ed25519_dalek::{Signature, VerifyingKey};
use hkdf::Hkdf;
use hpke::{
    Deserializable, Kem, OpModeR, Serializable, aead::AesGcm256, kdf::HkdfSha256,
    kem::X25519HkdfSha256,
};
use rand::{RngCore, rngs::OsRng};
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use zeroize::{Zeroize, Zeroizing};

use super::Client;

const BLOCK: usize = 4096;
const MAX_PLAIN: usize = 16 << 20;
const PREFIX: usize = 32 + 12;
pub(super) const TAG: usize = 16;
pub(super) const OVERHEAD: usize = PREFIX + TAG;

pub(super) fn valid_id(id: &str) -> bool {
    id.len() == 64
        && id
            .bytes()
            .all(|b| b.is_ascii_hexdigit() && !b.is_ascii_uppercase())
}

fn decode_id(id: &str) -> Result<[u8; 32]> {
    ensure!(valid_id(id), "Invalid vault identifier.");
    let mut bytes = [0; 32];
    hex::decode_to_slice(id, &mut bytes)?;
    Ok(bytes)
}

pub(super) fn digest(bytes: &[u8]) -> String {
    hex::encode(Sha256::digest(bytes))
}

fn verify(vault: &str, signature: &[u8], message: &[u8]) -> Result<()> {
    let key = VerifyingKey::from_bytes(&decode_id(vault)?)?;
    key.verify_strict(message, &Signature::from_slice(signature)?)
        .context("The tablet signature could not be verified.")
}

#[derive(Clone, Deserialize, Serialize)]
pub(super) struct Head {
    pub vault: String,
    pub sequence: u64,
    pub parent: String,
    pub manifest: String,
    pub signature: String,
}

impl Head {
    // Revisions refer to the hash of the canonical signed bytes, never serialized JSON.
    pub fn verified_id(&self, vault: &str) -> Result<String> {
        ensure!(
            self.vault == vault
                && self.sequence > 0
                && (self.sequence == 1) == self.parent.is_empty(),
            "Invalid tablet revision."
        );
        let mut msg = Vec::with_capacity(182);
        msg.extend_from_slice(b"rmcsv/v2/head\0");
        msg.extend_from_slice(&decode_id(vault)?);
        msg.extend_from_slice(&self.sequence.to_be_bytes());
        if self.sequence > 1 {
            msg.extend_from_slice(&decode_id(&self.parent)?);
        }
        msg.extend_from_slice(&decode_id(&self.manifest)?);
        let signature = STANDARD.decode(&self.signature)?;
        verify(vault, &signature, &msg)?;
        msg.extend_from_slice(&signature);
        Ok(digest(&msg))
    }
}

#[derive(Deserialize, Serialize)]
pub(super) struct Grant {
    pub vault: String,
    recipient: String,
    ciphertext: String,
    signature: String,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
struct Envelope {
    url: String,
    vault: String,
    epoch: u64,
    read_token: String,
    key: String,
    checkpoint: Head,
}

impl Drop for Envelope {
    fn drop(&mut self) {
        self.key.zeroize();
        self.read_token.zeroize();
    }
}

pub(super) struct Access {
    pub key: Zeroizing<[u8; 32]>,
    pub token: Zeroizing<String>,
    pub epoch: u64,
    pub first: Head,
}

type Kem25519 = X25519HkdfSha256;
type SecretKey = <Kem25519 as Kem>::PrivateKey;

pub(super) fn recipient(seed: &[u8]) -> Result<String> {
    let private = SecretKey::from_bytes(seed)?;
    Ok(hex::encode(Kem25519::sk_to_pk(&private).to_bytes()))
}

impl Grant {
    pub fn open(&self, seed: &[u8], vault: &str, server: &str) -> Result<Access> {
        ensure!(
            self.vault == vault && self.recipient == recipient(seed)?,
            "The tablet approval belongs to a different reader."
        );
        let envelope = STANDARD.decode(&self.ciphertext)?;
        ensure!(
            (48..=65536).contains(&envelope.len()),
            "Invalid tablet approval."
        );
        let info = format!("rmcsv/v2/reader-grant\0{vault}{}", self.recipient);
        let mut message = info.as_bytes().to_vec();
        message.extend_from_slice(&Sha256::digest(&envelope));
        verify(vault, &STANDARD.decode(&self.signature)?, &message)?;
        let private = SecretKey::from_bytes(seed)?;
        let enc = <Kem25519 as Kem>::EncappedKey::from_bytes(&envelope[..32])?;
        let clear = Zeroizing::new(
            hpke::single_shot_open::<AesGcm256, HkdfSha256, Kem25519>(
                &OpModeR::Base,
                &private,
                &enc,
                info.as_bytes(),
                &envelope[32..],
                &[],
            )
            .map_err(|_| anyhow!("Could not open the signed tablet approval."))?,
        );
        let data: Envelope = serde_json::from_slice(&clear)
            .map_err(|_| anyhow!("Invalid signed tablet approval."))?;
        ensure!(
            super::auth::server_url(&data.url)? == server,
            "This sign-in belongs to a different notebook server."
        );
        ensure!(
            data.vault == vault && data.epoch > 0 && valid_id(&data.read_token),
            "Invalid vault access."
        );
        data.checkpoint.verified_id(vault)?;
        let mut key = Zeroizing::new([0; 32]);
        ensure!(
            STANDARD.decode_slice(&data.key, &mut key[..])? == 32,
            "Invalid reader key."
        );
        Ok(Access {
            key,
            token: Zeroizing::new(data.read_token.clone()),
            epoch: data.epoch,
            first: data.checkpoint.clone(),
        })
    }
}

fn cipher(master: &[u8], salt: &[u8], label: &str) -> Result<Aes256Gcm> {
    let mut key = Zeroizing::new([0; 32]);
    Hkdf::<Sha256>::new(Some(salt), master)
        .expand(label.as_bytes(), &mut key[..])
        .map_err(|_| anyhow!("Could not derive the object key."))?;
    Ok(Aes256Gcm::new((&*key).into()))
}

// Proposal headers bind the ciphertext to a vault and proposal ID via AAD.
// Padded vault objects instead bind their object kind via the HKDF label.
pub(super) fn seal(master: &[u8], label: &str, aad: &[u8], clear: &[u8]) -> Result<Vec<u8>> {
    seal_with_payload(master, label, aad, clear, Zeroizing::default())
}

pub(super) fn seal_with_payload(
    master: &[u8],
    label: &str,
    aad: &[u8],
    header: &[u8],
    mut packet: Zeroizing<Vec<u8>>,
) -> Result<Vec<u8>> {
    let offset = PREFIX + header.len();
    let length = packet.len();
    // Imported files have spare capacity for framing. Generated documents
    // may need a new buffer. Keep the old one guarded until it is cleared.
    if packet.capacity() >= offset + length + TAG {
        packet.resize(offset + length, 0);
        packet.copy_within(..length, offset);
    } else {
        let mut next = Vec::with_capacity(offset + length + TAG);
        next.resize(offset, 0);
        next.extend_from_slice(&packet);
        packet = Zeroizing::new(next);
    }
    let (prefix, body) = packet.split_at_mut(PREFIX);
    OsRng.try_fill_bytes(prefix)?;
    let cipher = cipher(master, &prefix[..32], label)?;
    body[..header.len()].copy_from_slice(header);
    let tag = cipher
        .encrypt_in_place_detached(Nonce::from_slice(&prefix[32..]), aad, body)
        .map_err(|_| anyhow!("Could not encrypt the request."))?;
    packet.extend_from_slice(&tag);
    Ok(std::mem::take(&mut *packet))
}

pub(super) fn unseal<'a>(
    master: &[u8],
    label: &str,
    aad: &[u8],
    packet: &'a mut [u8],
) -> Result<&'a [u8]> {
    ensure!(packet.len() >= OVERHEAD, "Encrypted data is incomplete.");
    let (prefix, encrypted) = packet.split_at_mut(PREFIX);
    let (body, tag) = encrypted.split_at_mut(encrypted.len() - TAG);
    cipher(master, &prefix[..32], label)?
        .decrypt_in_place_detached(
            Nonce::from_slice(&prefix[32..]),
            aad,
            body,
            Tag::from_slice(tag),
        )
        .map_err(|_| anyhow!("Could not authenticate the encrypted data."))?;
    Ok(body)
}

// Keep large files and chunks in their authenticated allocation. Copy
// small records out when retaining the packet would mostly retain padding.
pub(super) fn take_plaintext(
    mut packet: Zeroizing<Vec<u8>>,
    offset: usize,
    size: usize,
) -> Vec<u8> {
    let start = PREFIX + offset;
    let range = start..start + size;
    if size < packet.capacity() / 2 {
        return packet[range].to_vec();
    }
    packet.copy_within(range, 0);
    packet[size..].zeroize();
    packet.truncate(size);
    std::mem::take(&mut *packet)
}

pub(super) fn ciphertext_len(size: usize) -> usize {
    (size + 4).next_multiple_of(BLOCK) + OVERHEAD
}

impl Client {
    pub fn verify_signature(&self, signature: &[u8], message: &[u8]) -> Result<()> {
        verify(self.vault_id(), signature, message)
    }

    pub fn open_object(&self, kind: &str, ciphertext: &[u8]) -> Result<Vec<u8>> {
        ensure!(
            matches!(kind, "chunk" | "manifest" | "screen-signal"),
            "Unexpected object type."
        );
        ensure!(
            (ciphertext_len(0)..=ciphertext_len(MAX_PLAIN)).contains(&ciphertext.len())
                && (ciphertext.len() - OVERHEAD).is_multiple_of(BLOCK),
            "Invalid encrypted object length."
        );
        let mut packet = Zeroizing::new(ciphertext.to_vec());
        let result = unseal(self.key(), &format!("rmcsv/v2/{kind}"), &[], &mut packet);
        let padded = if kind == "manifest" {
            result.context(
                "Your reader could not open this revision. Sign in again to renew access.",
            )?
        } else {
            result?
        };
        let size = u32::from_be_bytes(padded[..4].try_into()?) as usize;
        ensure!(
            size <= MAX_PLAIN && ciphertext_len(size) == ciphertext.len(),
            "Invalid object padding."
        );
        Ok(take_plaintext(packet, 4, size))
    }

    pub fn seal_object(&self, kind: &str, plaintext: &[u8]) -> Result<Vec<u8>> {
        ensure!(
            kind == "screen-answer" && plaintext.len() <= MAX_PLAIN,
            "Invalid screen answer."
        );
        let mut padded = Zeroizing::new(vec![0; ciphertext_len(plaintext.len()) - OVERHEAD]);
        padded[..4].copy_from_slice(&(plaintext.len() as u32).to_be_bytes());
        padded[4..4 + plaintext.len()].copy_from_slice(plaintext);
        seal(self.key(), "rmcsv/v2/screen-answer", &[], &padded)
    }
}
