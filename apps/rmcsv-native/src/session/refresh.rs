//! Refresh the signed library, sharing a single request across desktop windows.
use super::*;

pub(super) struct Refresh {
    worker: tokio::task::AbortHandle,
    pub(super) requested: bool,
    connected: watch::Receiver<bool>,
}

impl Session {
    // A tray or Screen Share window may outlive the entire library UI.
    // Stop speculative work without interrupting an upload or confirmed save.
    pub fn suspend_library(&mut self) {
        self.standby = true;
        self.index_environment.visible.clear();
        self.indexing.suspend();
        self.ink.share(false);
        self.ink = Default::default();
        self.indexing.invalidate();
        self.flush_settings();
        self.offline.stop_scanning();
        self.cancel_refresh();
    }

    pub(super) fn cancel_refresh(&mut self) {
        if let Some(poll) = self.polling.take() {
            poll.worker.abort();
            if poll.requested {
                self.status = None;
            }
            self.last_refresh = None;
        }
    }

    pub fn resume_library(&mut self, cx: &mut Context<Self>) {
        if std::mem::take(&mut self.standby) {
            self.ink.share(self.syncs_handwriting());
            self.check_cache(cx);
            self.refresh(self.library().is_some(), cx);
            self.schedule_index(cx);
        }
    }

    pub(super) fn replace(&mut self, catalog: Catalog, cx: &mut Context<Self>) -> bool {
        self.ink.share(self.syncs_handwriting());
        let library = &catalog.source;
        let previous = self.catalog.as_ref().map(|catalog| &catalog.source);
        let same_view = previous.is_some_and(|old| old.same_view(library));
        let changed = !same_view
            || previous.is_some_and(|old| {
                old.writable != library.writable || old.offline != library.offline
            });
        if self
            .catalog
            .as_ref()
            .is_none_or(|old| !old.same_rows(&catalog))
        {
            self.revision += 1;
            self.indexing.invalidate();
        }
        // A metadata-only revision still changes an original .rmdoc export.
        let advanced = previous.is_none_or(|old| old.revision != library.revision);
        if advanced {
            self.open_books.clear();
            // Drop obsolete page IDs only after the refreshed signed catalog
            // arrives. An offline or pending view can omit real documents.
            if !library.offline && library.pending_count == 0 && !library.docs.is_empty() {
                self.prefs
                    .positions
                    .retain(|id, _| library.find(id).is_some());
                self.prefs.recents.retain(|id| library.find(id).is_some());
                self.prefs
                    .bookmarks
                    .retain(|id, _| library.find(id).is_some());
            }
        }
        self.catalog = Some(catalog);
        // An edit receipt can win a race with polling. Check offline membership
        // against each new signed head regardless of how it arrived.
        if advanced {
            self.offline.clear_inventory();
            self.check_cache(cx);
        }
        self.schedule_index(cx);
        changed
    }

    fn refreshed(&mut self, result: Result<Catalog>, cx: &mut Context<Self>) -> bool {
        match result {
            Ok(library) => {
                let recovered = self.refresh_error.take().is_some();
                self.replace(library, cx) || recovered
            }
            Err(err) => {
                if let Some(catalog) = &mut self.catalog {
                    catalog.source.writable = false;
                }
                let message = err.to_string();
                let changed = self.refresh_error.as_ref() != Some(&message);
                self.refresh_error = Some(message);
                changed
            }
        }
    }

    pub fn refresh(&mut self, background: bool, cx: &mut Context<Self>) {
        if self.standby {
            return;
        }
        let Some(client) = self.client.clone() else {
            return;
        };
        let interval = if self.library().is_some_and(|l| l.offline) || self.refresh_error.is_some()
        {
            Duration::from_secs(2)
        } else {
            Duration::from_secs(20)
        };
        if self.status.is_some()
            || (background && self.last_refresh.is_some_and(|t| t.elapsed() < interval))
        {
            return;
        }
        if !background {
            self.status = Some("Refreshing…".into());
            self.refresh_error = None;
            cx.notify();
        }
        // A manual refresh can join an in-flight background request.
        if let Some(poll) = &mut self.polling {
            poll.requested |= !background;
            return;
        }
        let (connected, rx) = watch::channel(false);
        self.last_refresh = Some(Instant::now());
        let previous = self.library().cloned();
        let catalog = self.catalog.clone();
        let generation = self.generation;
        let task = self
            .runtime
            .spawn(async move { Catalog::prepare(catalog, client.refresh().await?).await });
        let ticket = task.id();
        self.polling = Some(Refresh {
            worker: task.abort_handle(),
            requested: !background,
            connected: rx,
        });
        cx.spawn(async move |this, cx| {
            let result = task
                .await
                .context("Could not refresh library")
                .and_then(|lib| lib);
            let _ = this.update(cx, |s, cx| {
                if s.generation != generation
                    || s.polling
                        .as_ref()
                        .is_none_or(|poll| poll.worker.id() != ticket)
                {
                    return;
                }
                let requested = s.polling.take().is_some_and(|p| p.requested);
                if requested {
                    s.status = None;
                }
                // A queued edit can finish before this callback. Publish a poll
                // even during an edit, but never replace a newer projection
                // or release a write hold with a pre-submission response.
                if let (Some(old), Some(current)) = (&previous, s.library())
                    && (!old.same_view(current) || (old.writable && !current.writable))
                {
                    if requested {
                        s.refresh(false, cx);
                    }
                    return;
                }
                if result.as_ref().is_ok_and(|catalog| !catalog.source.offline) {
                    let _ = connected.send(true);
                }
                let old_revision = s.library().map(|l| l.revision);
                if s.refreshed(result, cx) || requested {
                    if requested && old_revision == s.library().map(|l| l.revision) {
                        s.check_cache(cx);
                    }
                    cx.notify();
                }
            });
        })
        .detach();
    }

    pub fn live_enabled(&self) -> bool {
        !self.standby && !self.index_environment.sleeping && self.client.is_some()
    }

    pub fn active_refresh(&self) -> Option<watch::Receiver<bool>> {
        self.polling.as_ref().map(|p| p.connected.clone())
    }

    pub fn live_reader(&self) -> Option<(Client, bool)> {
        let ready = self.refresh_error.is_none() && self.library().is_some_and(|l| !l.offline);
        Some((self.client.clone()?, ready))
    }

    pub fn event_refresh(&mut self, cx: &mut Context<Self>) -> Option<watch::Receiver<bool>> {
        if self.polling.is_none() {
            self.last_refresh = None;
            self.refresh(true, cx);
        }
        self.active_refresh()
    }

    pub fn reconnecting(&mut self, cx: &mut Context<Self>) -> Option<watch::Receiver<bool>> {
        if !self.library().is_some_and(|lib| lib.offline) {
            return None;
        }
        self.refresh(true, cx);
        self.active_refresh()
    }
}
