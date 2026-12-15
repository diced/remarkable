use std::{fmt, time::Duration};

use super::{Client, crypto::Head};
use anyhow::{Result, anyhow, bail, ensure};
use reqwest::{RequestBuilder, Response, StatusCode, redirect::Policy};
use serde::de::DeserializeOwned;
use tokio_util::sync::CancellationToken;

#[derive(Debug)]
pub(super) struct Offline;

impl fmt::Display for Offline {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(
            f,
            "Could not reach the notebook server. Check your connection and try again."
        )
    }
}

impl std::error::Error for Offline {}

#[derive(Debug)]
pub(super) struct ResponseTooLarge;

impl fmt::Display for ResponseTooLarge {
    fn fmt(&self, out: &mut fmt::Formatter<'_>) -> fmt::Result {
        out.write_str("The server returned too much data.")
    }
}

impl std::error::Error for ResponseTooLarge {}

pub(super) fn http() -> Result<reqwest::Client> {
    http_with_timeout(Duration::from_secs(30))
}

pub(super) fn http_with_timeout(read_timeout: Duration) -> Result<reqwest::Client> {
    Ok(reqwest::Client::builder()
        .redirect(Policy::none())
        .connect_timeout(Duration::from_secs(10))
        .read_timeout(read_timeout)
        .build()?)
}

fn transport_error(error: reqwest::Error) -> anyhow::Error {
    if error.is_connect() || error.is_timeout() || error.is_body() || error.is_request() {
        Offline.into()
    } else {
        anyhow!("The server returned an invalid response.")
    }
}

pub(super) async fn read(mut response: Response, limit: usize) -> Result<Vec<u8>> {
    let length = response.content_length().unwrap_or_default();
    ensure!(length <= limit as u64, ResponseTooLarge);
    let mut out = Vec::with_capacity(length as usize);
    while let Some(bytes) = response.chunk().await.map_err(transport_error)? {
        ensure!(bytes.len() <= limit - out.len(), ResponseTooLarge);
        out.extend_from_slice(&bytes);
    }
    Ok(out)
}

pub(super) fn decode<T: DeserializeOwned>(bytes: &[u8]) -> Result<T> {
    serde_json::from_slice(bytes).map_err(|_| anyhow!("The notebook server returned invalid data."))
}

pub(super) async fn login_record<T: DeserializeOwned>(
    request: RequestBuilder,
    limit: usize,
) -> Result<T> {
    let res = request
        .timeout(Duration::from_secs(20))
        .send()
        .await
        .map_err(transport_error)?;
    match res.status() {
        StatusCode::OK => decode(&read(res, limit).await?),
        StatusCode::UNAUTHORIZED | StatusCode::NOT_FOUND => {
            bail!("Check the server address and your sign-in details.")
        }
        StatusCode::TOO_MANY_REQUESTS => bail!("Too many sign-in attempts. Try again later."),
        _ => bail!("The server could not open this sign-in."),
    }
}

async fn send(request: RequestBuilder, stop: &CancellationToken) -> Result<Response> {
    tokio::select! {
        _ = stop.cancelled() => bail!("Signed out."),
        result = request.send() => result.map_err(transport_error),
    }
}

impl Client {
    pub(super) async fn request(&self, request: RequestBuilder) -> Result<Response> {
        self.active()?;
        send(request.bearer_auth(self.read_token()), &self.inner.stop).await
    }

    pub(super) async fn get_optional(
        &self,
        suffix: &str,
        limit: usize,
        older_route: bool,
    ) -> Result<Option<Vec<u8>>> {
        let url = format!("{}{suffix}", self.vault_url());
        let response = self
            .request(self.http().get(url).timeout(Duration::from_secs(45)))
            .await?;
        match response.status() {
            StatusCode::OK => tokio::select! {
                _ = self.inner.stop.cancelled() => bail!("Signed out."),
                result = read(response, limit) => Ok(Some(result?)),
            },
            StatusCode::NOT_FOUND | StatusCode::METHOD_NOT_ALLOWED if older_route => Ok(None),
            StatusCode::FORBIDDEN
                if suffix.starts_with("/object-batch/")
                    || suffix.contains('-') && suffix.starts_with("/revisions/") =>
            {
                Ok(None)
            }
            StatusCode::UNAUTHORIZED | StatusCode::FORBIDDEN => {
                bail!("Access expired. Sign in again with your current credentials.")
            }
            status if status.is_server_error() => Err(Offline.into()),
            _ => bail!(
                "The server could not supply this part of the library. Your last trusted revision is preserved."
            ),
        }
    }

    pub(super) async fn get(&self, suffix: &str, limit: usize) -> Result<Vec<u8>> {
        self.get_optional(suffix, limit, false)
            .await?
            .ok_or_else(|| anyhow!("The server could not supply this part of the library."))
    }

    // Every transition between trusted pins must include every intervening signature.
    // Each range is anchored at a fixed revision even if the tablet publishes again.
    pub(super) async fn prove_lineage(
        &self,
        tip: &Head,
        sequence: u64,
        expected_id: &str,
    ) -> Result<()> {
        let mut id = tip.verified_id(self.vault_id())?;
        ensure!(
            sequence > 0 && tip.sequence >= sequence,
            "The server returned an older library."
        );
        if sequence < tip.sequence {
            id = tip.parent.clone();
            let mut hi = tip.sequence - 1;
            let mut batches = true;
            while hi > sequence {
                let lo = (sequence + 1).max(hi.saturating_sub(63));
                let count = (hi - lo + 1) as usize;
                let packed = if batches && count > 1 {
                    self.get_optional(&format!("/revisions/{lo}-{hi}"), count * 8192, true)
                        .await?
                } else {
                    None
                };
                let rows = match packed {
                    Some(bytes) => {
                        let rows: Vec<Head> = decode(&bytes)?;
                        ensure!(rows.len() == count, "Incomplete signed revision history.");
                        rows
                    }
                    None => {
                        batches = false;
                        vec![decode(&self.get(&format!("/revisions/{hi}"), 8192).await?)?]
                    }
                };
                for head in rows.into_iter().rev() {
                    ensure!(
                        head.sequence == hi && head.verified_id(self.vault_id())? == id,
                        "Tablet revision history diverged."
                    );
                    id = head.parent;
                    hi -= 1;
                }
            }
        }
        ensure!(
            id == expected_id,
            "The library disagrees with your last trusted revision."
        );
        Ok(())
    }
}
