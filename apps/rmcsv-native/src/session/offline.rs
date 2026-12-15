//! Availability reflects the encrypted cache, which may evict older books.
//! Normal opens still authenticate every object against the signed snapshot.
use super::*;
use std::collections::HashSet;
use tokio::task::AbortHandle;

#[derive(Default)]
pub struct Offline {
    inventory: Option<Inventory>,
    membership: u64,
    scan: Option<AbortHandle>,
    rescan: bool,
    observer: Option<gpui::Task<()>>,
    download: Option<(String, AbortHandle)>,
}

struct Inventory {
    ids: Arc<HashSet<String>>,
    bytes: u64,
    budget: u64,
}

impl Offline {
    pub(super) fn clear_inventory(&mut self) {
        self.inventory = None;
    }

    // An incomplete download can change the byte count without changing the list.
    pub fn revision(&self) -> Option<u64> {
        self.inventory.as_ref().map(|_| self.membership)
    }

    pub fn checking(&self) -> bool {
        self.scan.is_some() || self.download.is_some()
    }

    pub fn contains(&self, id: &str) -> bool {
        self.inventory.as_ref().is_some_and(|i| i.ids.contains(id))
    }

    pub fn file_count(&self) -> Option<usize> {
        self.inventory.as_ref().map(|info| info.ids.len())
    }

    pub fn downloading(&self) -> Option<&str> {
        self.download.as_ref().map(|(id, _)| id.as_str())
    }

    // A user-requested download belongs to the session. A library window
    // may be closed while the tray or Screen Share is still open.
    pub(super) fn stop_scanning(&mut self) {
        self.observer = None;
        self.rescan = false;
        if let Some(worker) = self.scan.take() {
            worker.abort();
        }
    }

    pub(super) fn cancel(&mut self) {
        self.stop_scanning();
        self.cancel_download();
    }

    fn cancel_download(&mut self) {
        if let Some((_, worker)) = self.download.take() {
            worker.abort();
        }
    }
}

impl Session {
    pub(super) fn check_cache(&mut self, cx: &mut Context<Self>) {
        if self.standby || !self.remember {
            return;
        }
        let Some(client) = self.client.clone() else {
            return;
        };
        if self.offline.observer.is_none()
            && let Some(mut commits) = client.cache_changes()
        {
            self.offline.observer = Some(cx.spawn(async move |this, cx| {
                while commits.changed().await.is_ok() {
                    // Wait for a quiet quarter-second after a burst of commits.
                    // Continuous activity still gets an update every two seconds.
                    for _ in 0..8 {
                        cx.background_executor()
                            .timer(Duration::from_millis(250))
                            .await;
                        match commits.has_changed() {
                            Ok(true) => {
                                commits.borrow_and_update();
                            }
                            Ok(false) => break,
                            Err(_) => return,
                        }
                    }
                    if this.update(cx, |s, cx| s.check_cache(cx)).is_err() {
                        break;
                    }
                }
            }));
        }
        // A download updates the cache in many batches. Its finalizer requests
        // the inventory once, and commits during a scan need only one follow-up.
        if self.offline.download.is_some() {
            return;
        }
        if self.offline.scan.is_some() {
            self.offline.rescan = true;
            return;
        }
        let previous = self.offline.inventory.as_ref().map(|i| i.ids.clone());
        let worker = self.runtime.spawn(async move {
            let info = client.offline_files().await.ok()?;
            // Compare the snapshot's unique IDs off the UI thread. Partial
            // cache writes usually leave the set of complete books unchanged.
            let ids = previous
                .filter(|ids| {
                    ids.len() == info.documents.len()
                        && info.documents.iter().all(|id| ids.contains(id))
                })
                .unwrap_or_else(|| Arc::new(info.documents.into_iter().collect()));
            let inventory = Inventory {
                ids,
                bytes: info.bytes,
                budget: info.budget,
            };
            Some((info.revision, inventory))
        });
        let ticket = worker.id();
        self.offline.scan = Some(worker.abort_handle());
        cx.spawn(async move |this, cx| {
            let result = worker.await;
            let _ = this.update(cx, |s, cx| {
                if s.offline.scan.as_ref().is_none_or(|h| h.id() != ticket) {
                    return;
                }
                s.offline.scan = None;
                if std::mem::take(&mut s.offline.rescan) {
                    s.check_cache(cx);
                    return;
                }
                let Ok(Some((revision, inventory))) = result else {
                    s.offline.clear_inventory();
                    cx.notify();
                    return;
                };
                if s.library().is_none_or(|l| l.revision != revision) {
                    return;
                }
                if let Some(previous) = &s.offline.inventory
                    && Arc::ptr_eq(&previous.ids, &inventory.ids)
                {
                    if previous.bytes == inventory.bytes && previous.budget == inventory.budget {
                        return;
                    }
                } else {
                    s.offline.membership += 1;
                }
                s.offline.inventory = Some(inventory);
                cx.notify();
            });
        })
        .detach();
    }

    pub fn cancel_download(&mut self, cx: &mut Context<Self>) {
        self.offline.cancel_download();
        self.check_cache(cx);
        cx.notify();
    }

    pub fn download(&mut self, id: String, cx: &mut Context<Self>) {
        let Some(client) = self.client.clone() else {
            return;
        };
        let Some(lib) = self.library() else { return };
        if !self.remember
            || lib.offline
            || self.offline.downloading().is_some()
            || self.storage.clearing.is_some()
        {
            return;
        }
        let revision = lib.revision;
        let key = id.clone();
        let worker = self
            .runtime
            .spawn(async move { client.download(&key, revision).await });
        let ticket = worker.id();
        self.offline.download = Some((id, worker.abort_handle()));
        cx.notify();
        cx.spawn(async move |this, cx| {
            let result = worker.await.context("Download stopped.").and_then(|v| v);
            let _ = this.update(cx, |s, cx| {
                if s.offline
                    .download
                    .as_ref()
                    .is_none_or(|(_, job)| job.id() != ticket)
                {
                    return;
                }
                s.offline.download = None;
                if let Err(error) = result
                    && s.error.is_none()
                {
                    s.error = Some(error.to_string());
                }
                s.check_cache(cx);
                cx.notify();
            });
        })
        .detach();
    }
}
