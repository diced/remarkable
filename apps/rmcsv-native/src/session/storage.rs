//! Storage is measured on demand, never on a render or an indexing tick.
use super::{Job, Session};
use crate::protocol::{LocalData, ServerUsage, StorageUsage};
use gpui::{Context, EventEmitter};

pub struct ClearingIndex;
impl EventEmitter<ClearingIndex> for Session {}

#[derive(Default)]
pub struct Storage {
    pub usage: Option<StorageUsage>,
    pub remote: Option<ServerUsage>,
    pub measuring_server: bool,
    pub removing_shared: bool,
    pub reading: bool,
    pub clearing: Option<LocalData>,
    pub error: Option<&'static str>,
    pub message: Option<&'static str>,
}

impl Storage {
    pub fn clearing_index(&self) -> bool {
        self.clearing == Some(LocalData::Handwriting)
    }

    fn local_busy(&self) -> bool {
        self.reading || self.clearing.is_some() || self.removing_shared
    }

    pub fn busy(&self) -> bool {
        self.local_busy() || self.measuring_server
    }
}

impl Session {
    pub fn measure_storage(&mut self, cx: &mut Context<Self>) {
        self.storage.message = None;
        self.read_storage(cx);
    }

    fn read_storage(&mut self, cx: &mut Context<Self>) {
        let Some(client) = self.client.clone() else {
            return;
        };
        if self.storage.local_busy() {
            return;
        }
        self.storage.reading = true;
        let generation = self.generation;
        // Keep the last measurements visible until each side finishes.
        if !self.verified_online() {
            self.storage.remote = None;
        } else if !self.storage.measuring_server {
            self.storage.measuring_server = true;
            let remote = client.clone();
            let task = self
                .runtime
                .spawn(async move { remote.server_usage().await });
            cx.spawn(async move |owner, cx| {
                let result = task.await;
                let _ = owner.update(cx, |s, cx| {
                    if s.generation == generation {
                        s.storage.measuring_server = false;
                        s.storage.remote = result.ok().and_then(Result::ok);
                        cx.notify();
                    }
                });
            })
            .detach();
        }
        let task = self
            .runtime
            .spawn(async move { client.storage_usage().await });
        cx.spawn(async move |owner, cx| {
            let result = task.await;
            let _ = owner.update(cx, |s, cx| {
                if generation != s.generation {
                    return;
                }
                s.storage.reading = false;
                match result {
                    Ok(Ok(usage)) => {
                        s.storage.usage = Some(usage);
                        s.storage.error = None;
                    }
                    _ => {
                        s.storage.usage = None;
                        s.storage.error = Some("Couldn’t read storage. Try refreshing.");
                    }
                }
                cx.notify();
            });
        })
        .detach();
        cx.notify();
    }

    pub fn can_clear_shared_ink(&self) -> bool {
        !self.storage.busy()
            && !self.saving()
            && self.writable()
            && self
                .storage
                .remote
                .is_some_and(|usage| usage.handwriting.count > 0)
    }

    pub fn clear_shared_ink(&mut self, cx: &mut Context<Self>) {
        if !self.can_clear_shared_ink() {
            return;
        }
        let Some(client) = self.client.clone() else {
            return;
        };
        if self.syncs_handwriting() {
            self.toggle_handwriting_sync(cx)
        }
        self.storage.removing_shared = true;
        self.storage.message = None;
        self.task(
            Job::Write("Removing synced handwriting…"),
            async move { Ok(client.clear_shared_ink().await) },
            |s, result, cx| {
                s.storage.removing_shared = false;
                s.storage.message = Some(if result.is_ok() {
                    "Synced results removed."
                } else {
                    "Couldn’t clear synced results."
                });
                s.schedule_index(cx);
                s.read_storage(cx);
                Ok(())
            },
            cx,
        )
    }

    pub fn can_clear(&self, data: LocalData) -> bool {
        if self.storage.local_busy()
            || self.saving()
            || self.status.is_some()
            || self.library().is_none()
        {
            return false;
        }
        let Some(usage) = self.storage.usage else {
            return false;
        };
        match data {
            LocalData::OfflineFiles => {
                usage.removable_bytes > 0
                    && self.offline.downloading().is_none()
                    && !self.indexing.running()
            }
            LocalData::Handwriting => usage.index_records > 0 || self.indexing.running(),
        }
    }

    pub fn clear_local(&mut self, data: LocalData, cx: &mut Context<Self>) {
        if !self.can_clear(data) {
            return;
        }
        let Some(client) = self.client.clone() else {
            return;
        };
        self.storage.clearing = Some(data);
        self.storage.message = None;
        if data == LocalData::Handwriting {
            self.indexing.suspend();
            self.ink.share(false);
            self.ink = Default::default();
            self.ink.share(self.syncs_handwriting());
            cx.emit(ClearingIndex);
        }
        self.task(
            Job::Write("Clearing local data…"),
            async move { Ok(client.clear_local(data).await) },
            move |s, result, cx| {
                s.storage.clearing = None;
                if result.is_ok() {
                    s.storage.message = Some(match data {
                        LocalData::OfflineFiles => {
                            s.offline.clear_inventory();
                            s.check_cache(cx);
                            "Offline copies removed."
                        }
                        LocalData::Handwriting => {
                            s.indexing.cleared();
                            "Handwriting index cleared."
                        }
                    });
                } else {
                    s.storage.message = Some("Couldn’t clear local data. Try again.");
                }
                s.schedule_index(cx);
                s.read_storage(cx);
                Ok(())
            },
            cx,
        );
    }
}
