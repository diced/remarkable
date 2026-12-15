//! Exchange recognized lines, never local search tables or partial checkpoints.
use super::{Catalog, Client, Line, Record, Sheet, Target, index::BUDGET};
use crate::protocol::InkInventory;
use anyhow::{Context, Result, ensure};
use serde::{Deserialize, Serialize};
use std::{sync::Arc, time::Duration};
use tokio::{task::spawn_blocking, time::timeout};
use tokio_util::sync::CancellationToken;
use zeroize::Zeroizing;

#[derive(Serialize, Deserialize)]
// Postcard field order is part of the v1 wire format.
struct Page {
    page: usize,
    key: [u8; 32],
    lines: Arc<[Line]>,
}

fn valid_box([x, y, w, h]: [f32; 4]) -> bool {
    x >= 0. && y >= 0. && w > 0. && h > 0. && x + w <= 1.001 && y + h <= 1.001
}

fn valid_line(line: &Line) -> bool {
    !line.text.is_empty()
        && valid_box(line.bounds)
        && (0.0..=1.0).contains(&line.y)
        && line.alternatives.len() <= 3
        && line.words.iter().all(|word| {
            word.start < word.end
                && line.text.get(word.start..word.end).is_some()
                && valid_box(word.bounds)
        })
}

fn decode(bytes: &[u8], source: [u8; 32]) -> Result<Arc<Record>> {
    let (pages, remaining) = postcard::take_from_bytes::<Vec<Page>>(bytes)?;
    ensure!(
        remaining.is_empty() && !pages.is_empty() && pages.len() <= 65535,
        "Invalid handwriting pages."
    );
    let mut book = Record::new(source);
    let mut budget = BUDGET;
    for page in pages {
        ensure!(
            page.page < 65535
                && book.pages.last().is_none_or(|last| last.page < page.page)
                && page.lines.iter().all(valid_line),
            "Invalid handwriting coordinates."
        );
        let sheet = Sheet::new(page.page, page.key, page.lines);
        budget = budget
            .checked_sub(sheet.bytes())
            .context("Handwriting too large.")?;
        book.pages.push(Arc::new(sheet));
    }
    book.complete = true;
    book.build();
    ensure!(book.bytes() <= BUDGET, "Handwriting too large.");
    Ok(Arc::new(book))
}

impl Catalog {
    pub(crate) fn share(&self, enabled: bool) {
        let mut state = self.sharing.lock().unwrap();
        if !enabled {
            if let Some(stop) = state.take() {
                stop.cancel()
            }
        } else if state.is_none() {
            *state = Some(CancellationToken::new());
        }
    }
}

struct Remote {
    until_disabled: CancellationToken,
    inventory: InkInventory,
}

#[derive(Default)]
pub(super) struct Exchange {
    remote: Option<Remote>,
    pub failed: bool,
    pub transferred: usize,
}

impl Exchange {
    pub fn active(&self) -> bool {
        self.remote
            .as_ref()
            .is_some_and(|remote| !remote.until_disabled.is_cancelled())
    }

    pub async fn start(&mut self, client: &Client, catalog: &Catalog) {
        let Some(until_disabled) = catalog.sharing.lock().unwrap().clone() else {
            return;
        };
        let result = tokio::select! {
            biased;
            _ = until_disabled.cancelled() => return,
            result = timeout(Duration::from_secs(8), client.ink_inventory()) => result,
        };
        if let Ok(Ok(inventory)) = result {
            self.remote = Some(Remote {
                until_disabled,
                inventory,
            });
        } else {
            self.failed = true;
        }
    }

    pub fn available(&self, client: &Client, target: &Target, source: &[u8; 32]) -> bool {
        self.remote.as_ref().is_some_and(|remote| {
            client
                .ink_slot(&target.id, source)
                .is_ok_and(|slot| remote.inventory.contains(&slot))
        })
    }

    pub async fn receive(
        &mut self,
        client: &Client,
        target: &Target,
        source: [u8; 32],
    ) -> Option<Arc<Record>> {
        let remote = self.remote.as_ref()?;
        let slot = client.ink_slot(&target.id, &source).ok()?;
        if !remote.inventory.contains(&slot) {
            return None;
        }
        let download = async {
            let bytes = client.download_ink(&slot).await?;
            spawn_blocking(move || decode(&bytes, source)).await?
        };
        let result = tokio::select! {
            biased;
            _ = remote.until_disabled.cancelled() => return None,
            result = timeout(Duration::from_secs(15), download) => result,
        };
        match result {
            Ok(Ok(record)) => {
                self.transferred += 1;
                Some(record)
            }
            error => {
                self.failed = true;
                // A slow connection must not hold up every uncached book.
                if error.is_err() {
                    self.remote = None
                }
                None
            }
        }
    }

    pub async fn send(&mut self, client: &Client, target: &Target, book: Arc<Record>) {
        let Some(remote) = &self.remote else { return };
        if !book.complete || book.skipped || book.pages.is_empty() || self.failed {
            return;
        }
        let Ok(slot) = client.ink_slot(&target.id, &book.source) else {
            return;
        };
        if remote.inventory.contains(&slot) {
            return;
        }
        let upload = async {
            let current = client
                .handwriting_source(&target.id, target.revision)
                .await?;
            ensure!(current == book.source, "Document changed.");
            let data = spawn_blocking(move || {
                let pages: Vec<_> = book
                    .pages
                    .iter()
                    .map(|p| Page {
                        page: p.page,
                        key: p.key,
                        lines: p.lines.clone(),
                    })
                    .collect();
                postcard::to_allocvec(&pages).map(Zeroizing::new)
            })
            .await??;
            client.upload_ink(&remote.inventory, &slot, data).await
        };
        let result = tokio::select! {
            biased;
            _ = remote.until_disabled.cancelled() => return,
            result = upload => result,
        };
        if result.is_ok() {
            self.transferred += 1;
        } else {
            self.failed = true;
        }
    }
}
