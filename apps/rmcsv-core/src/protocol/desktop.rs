//! Reader notifications are hints. Only a successfully verified refresh advances the cursor.
use super::{
    Client,
    changes::Row,
    crypto::{Head, valid_id},
    transport,
};
use anyhow::{Result, bail, ensure};
use reqwest::StatusCode;
use serde::Deserialize;
use std::time::{Duration, Instant};

#[derive(Deserialize)]
pub(super) struct State {
    pub cursor: String,
    pub head: Head,
    pub proposals: Vec<Row>,
}

#[derive(Clone, Copy, Deserialize)]
pub struct Totals {
    pub bytes: u64,
    pub count: u64,
}

#[derive(Clone, Copy, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ServerUsage {
    pub total_bytes: u64,
    pub objects: Totals,
    pub revisions: Totals,
    pub pending: Totals,
    pub pending_limit: Totals,
    pub conflicts: u64,
    pub preview_bytes: u64,
    pub handwriting: Totals,
    pub handwriting_limit: Totals,
}

impl Client {
    pub(super) async fn desktop_state(&self) -> Result<State> {
        let Some(bytes) = self.get_optional("/state", 1 << 20, true).await? else {
            bail!("Update the rmcsv server before opening this library.")
        };
        let state: State = transport::decode(&bytes)?;
        ensure!(valid_id(&state.cursor), "Invalid library cursor.");
        Self::validate_changes(&state.proposals)?;
        Ok(state)
    }

    pub async fn server_usage(&self) -> Result<ServerUsage> {
        let res = self
            .request(
                self.http()
                    .get(format!("{}/usage", self.vault_url()))
                    .timeout(Duration::from_secs(15)),
            )
            .await?;
        ensure!(
            res.status() == StatusCode::OK,
            "Server statistics unavailable."
        );
        let usage: ServerUsage = transport::decode(&transport::read(res, 8192).await?)?;
        let bytes = [
            usage.objects.bytes,
            usage.revisions.bytes,
            usage.pending.bytes,
            usage.preview_bytes,
            usage.handwriting.bytes,
        ];
        ensure!(
            bytes.into_iter().try_fold(0u64, u64::checked_add) == Some(usage.total_bytes)
                && usage.conflicts <= usage.pending.count
                && usage.pending.count <= usage.pending_limit.count
                && usage.pending.bytes <= usage.pending_limit.bytes
                && usage.handwriting.bytes <= usage.handwriting_limit.bytes
                && usage.handwriting.count <= usage.handwriting_limit.count,
            "Invalid server statistics."
        );
        Ok(usage)
    }

    /// No session/update locks are held while waiting. A 50s idle reply
    /// renews the subscription without reopening or projecting the library.
    pub async fn wait_for_change(&self) -> Result<()> {
        let Some(cursor) = self.inner.session.lock().await.cursor.clone() else {
            bail!("Waiting for the first verified refresh.")
        };
        let http = self
            .inner
            .listener
            .get_or_try_init(|| async { transport::http_with_timeout(Duration::from_secs(65)) })
            .await?;
        let url = format!("{}/events/{cursor}", self.vault_url());
        loop {
            let started = Instant::now();
            let response = self
                .request(http.get(&url).timeout(Duration::from_secs(70)))
                .await?;
            match response.status() {
                StatusCode::OK => {
                    transport::read(response, 256).await?;
                    return Ok(());
                }
                StatusCode::NO_CONTENT if started.elapsed() >= Duration::from_secs(5) => {}
                _ => bail!("Live updates unavailable."),
            }
        }
    }
}
