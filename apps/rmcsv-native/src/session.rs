//! Shared by library, reader and Screen Share windows. Only verified catalogs
//! replace the current view. Publishing and refreshing run in a single queue.
use crate::{
    documents::Document as Book,
    protocol::{Client, Document, Library},
    screen,
};
use anyhow::{Context as _, Result};
use gpui::{Context, WindowHandle};
use std::{
    collections::BTreeMap,
    path::PathBuf,
    sync::{Arc, Weak},
    time::{Duration, Instant},
};
use tokio::{runtime::Handle, sync::watch};
use tokio_util::task::TaskTracker;

mod indexing;
mod power;
pub use indexing::{IndexingChanged, Schedule};
mod preferences;
pub use preferences::{BookmarksChanged, FileSort, Preferences, SortColumn};
mod catalog;
use catalog::Catalog;
pub use catalog::{Index, path, search_text};
mod offline;
mod storage;
pub use storage::ClearingIndex;
mod uploads;
pub use uploads::Submission;

mod refresh;
use refresh::Refresh;

enum Job {
    Read(&'static str),
    Write(&'static str),
}

pub struct Session {
    pub runtime: Handle,
    // A confirmed save or sign-out must finish before the runtime goes away.
    pub finalizers: TaskTracker,
    pending_writes: usize,
    pub failed_writes: u64,
    dir: PathBuf,
    pub client: Option<Client>,
    catalog: Option<Catalog>,
    open_books: BTreeMap<String, Weak<Book>>,
    pub prefs: Preferences,
    pub clipboard: crate::clipboard::Snapshot,
    pub pairing_warning: bool,
    pub pairing_check: Option<tokio::task::AbortHandle>,
    pub offline: offline::Offline,
    pub storage: storage::Storage,
    pub ink: Arc<crate::handwriting::Catalog>,
    pub indexing: indexing::Indexing,
    index_environment: indexing::Environment,
    pub status: Option<String>,
    pub error: Option<String>,
    pub generation: u64,
    pub revision: u64,
    pub recents_revision: u64,
    pub failed_resume: bool,
    pub remember: bool,
    share: Option<WindowHandle<screen::ScreenWindow>>,
    last_refresh: Option<Instant>,
    polling: Option<Refresh>,
    standby: bool,
    refresh_error: Option<String>,
    task_id: u64,
    settings_due: Option<crate::ui::Debounce>,
}

impl Session {
    pub fn new(runtime: Handle, dir: PathBuf, cx: &mut Context<Self>) -> Self {
        let prefs = Preferences::load(&dir);
        let mut state = Self {
            runtime,
            finalizers: TaskTracker::new(),
            pending_writes: 0,
            failed_writes: 0,
            dir,
            client: None,
            catalog: None,
            open_books: BTreeMap::new(),
            prefs,
            clipboard: Default::default(),
            pairing_warning: false,
            pairing_check: None,
            offline: Default::default(),
            storage: Default::default(),
            ink: Default::default(),
            indexing: Default::default(),
            index_environment: Default::default(),
            status: None,
            error: None,
            generation: 0,
            revision: 0,
            recents_revision: 0,
            failed_resume: false,
            remember: false,
            share: None,
            last_refresh: None,
            polling: None,
            standby: false,
            refresh_error: None,
            task_id: 0,
            settings_due: None,
        };
        Self::observe_index_environment(cx);
        state.resume(cx);
        cx.on_app_quit(|state, _| {
            if let Some(check) = state.pairing_check.take() {
                check.abort();
            }
            state.indexing.suspend();
            state.flush_settings();
            let finalizers = state.finalizers.clone();
            finalizers.close();
            async move { finalizers.wait().await }
        })
        .detach();
        state
    }

    pub fn resume(&mut self, cx: &mut Context<Self>) {
        if self.status.is_some() || self.client.is_some() {
            return;
        }
        self.failed_resume = true;
        let dir = self.dir.clone();
        self.task(
            Job::Read("Opening…"),
            async move {
                let client = Client::resume(dir).await?;
                let cached = if let Some(c) = &client {
                    match c.cached_library().await.ok().flatten() {
                        Some(library) => Some(Catalog::prepare(None, library).await?),
                        None => None,
                    }
                } else {
                    None
                };
                Ok((client, cached))
            },
            |s, (client, cached), cx| {
                s.failed_resume = false;
                if let Some(c) = client {
                    s.remember = true;
                    s.client = Some(c);
                    if let Some(lib) = cached {
                        s.replace(lib, cx);
                        s.refresh(true, cx);
                    } else {
                        s.refresh(false, cx);
                    }
                }
                Ok(())
            },
            cx,
        );
    }

    pub fn saving(&self) -> bool {
        self.pending_writes > 0
    }

    pub fn begin_write(&mut self, cx: &mut Context<Self>) {
        self.pending_writes += 1;
        cx.notify();
    }

    pub fn end_write(&mut self, success: bool, cx: &mut Context<Self>) {
        self.pending_writes -= 1;
        if !success {
            self.failed_writes += 1;
        }
        cx.notify();
    }

    fn task<T: Send + 'static>(
        &mut self,
        kind: Job,
        job: impl Future<Output = Result<T>> + Send + 'static,
        done: impl FnOnce(&mut Self, T, &mut Context<Self>) -> Result<()> + 'static,
        cx: &mut Context<Self>,
    ) {
        if self.status.is_some() {
            return;
        }
        self.task_id += 1;
        let status = match kind {
            Job::Read(label) | Job::Write(label) => label,
        };
        self.status = Some(status.to_owned());
        self.error = None;
        let writing = matches!(kind, Job::Write(_));
        let task = if writing {
            self.begin_write(cx);
            self.finalizers.spawn_on(job, &self.runtime)
        } else {
            self.runtime.spawn(job)
        };
        cx.spawn(async move |this, cx| {
            let result = task
                .await
                .context("Background worker stopped")
                .and_then(|r| r);
            let _ = this.update(cx, |s, cx| {
                s.status = None;
                // Other windows can report unrelated errors during a save.
                let completed = result.and_then(|value| done(s, value, cx));
                let ok = completed.is_ok();
                if let Err(error) = completed {
                    s.error = Some(error.to_string());
                }
                if writing {
                    // Update the saved draft version before evaluating a queued quit.
                    let owner = cx.weak_entity();
                    cx.defer(move |cx| {
                        let _ = owner.update(cx, |s, cx| s.end_write(ok, cx));
                    });
                }
                cx.notify();
            });
        })
        .detach();
        cx.notify();
    }

    pub fn login(
        &mut self,
        url: String,
        username: String,
        password: zeroize::Zeroizing<String>,
        remember: bool,
        cx: &mut Context<Self>,
    ) {
        let dir = self.dir.clone();
        self.task(
            Job::Read("Signing in…"),
            Client::login(dir, url, username, password, remember),
            move |s, c, cx| {
                s.remember = remember;
                s.client = Some(c);
                s.failed_resume = false;
                s.refresh(false, cx);
                Ok(())
            },
            cx,
        )
    }
    pub fn can_sign_out(&self) -> bool {
        !self.saving()
            && (self.status.is_none() || self.polling.as_ref().is_some_and(|p| p.requested))
    }

    pub fn logout(&mut self, cx: &mut Context<Self>) {
        if !self.can_sign_out() {
            return;
        }
        // A refresh can be interrupted. Only writes and account operations
        // need to finish before removing the local library.
        self.status = None;
        self.generation += 1;
        self.cancel_refresh();
        self.indexing = Default::default();
        self.ink.share(false);
        self.ink = Default::default();
        self.offline.cancel();
        self.offline = Default::default();
        self.storage = Default::default();
        self.refresh_error = None;
        self.remember = false;
        self.settings_due = None;
        if let Some(share) = self.share.take() {
            let _ = share.update(cx, |_, w, _| w.remove_window());
        }
        self.catalog = None;
        self.open_books.clear();
        self.revision += 1;
        self.prefs = Preferences::default();
        self.last_refresh = None;
        self.failed_resume = true;
        let dir = self.dir.clone();
        let client = self.client.take();
        self.task(
            Job::Write("Signing out…"),
            async move {
                if let Some(c) = client {
                    c.sign_out().await
                } else {
                    Client::forget(dir).await
                }
            },
            |s, _, _| {
                s.failed_resume = false;
                Ok(())
            },
            cx,
        );
    }
    pub fn notice(&self) -> Option<&str> {
        self.error.as_deref().or(self.refresh_error.as_deref())
    }

    pub fn dismiss_notice(&mut self) {
        if self.error.take().is_none() {
            self.refresh_error = None;
        }
    }

    pub fn library(&self) -> Option<&Library> {
        self.catalog.as_ref().map(|c| &c.source)
    }

    pub fn shared_book(&self, id: &str) -> Option<(u64, Document, Arc<Book>)> {
        let library = self.library()?;
        let item = library.find(id).filter(|d| !d.pending)?;
        let book = self.open_books.get(id)?.upgrade()?;
        Some((library.revision, item.clone(), book))
    }

    // Share only with readers of the same signed snapshot. No decrypted
    // document is kept alive by the session after its last owner closes.
    pub fn register_book(&mut self, revision: u64, item: &Document, book: Arc<Book>) -> Arc<Book> {
        if item.pending
            || item.content_revision == 0
            || book.preview_error.is_some()
            || self.library().is_none_or(|l| l.revision != revision)
        {
            return book;
        }
        self.open_books.retain(|_, weak| weak.strong_count() > 0);
        if let Some(open) = self.open_books.get(&item.id).and_then(Weak::upgrade) {
            return open;
        }
        self.open_books
            .insert(item.id.clone(), Arc::downgrade(&book));
        book
    }

    pub fn indexed_library(&self) -> Option<(&Library, &Arc<Index>)> {
        self.catalog.as_ref().map(|c| (&c.source, &c.index))
    }

    pub fn verified_online(&self) -> bool {
        self.library().is_some_and(|l| !l.offline && l.writable)
    }

    pub fn writable(&self) -> bool {
        self.status.is_none() && self.verified_online()
    }

    pub fn dismiss(&mut self, id: String, cx: &mut Context<Self>) {
        if self.writable()
            && !self.saving()
            && let Some(client) = self.client.clone()
        {
            let catalog = self.catalog.clone();
            self.task(
                Job::Write("Dismissing…"),
                async move { Catalog::prepare(catalog, client.dismiss(&id).await?).await },
                |s, l, cx| {
                    s.replace(l, cx);
                    Ok(())
                },
                cx,
            );
        }
    }
    pub fn share(&mut self, cx: &mut Context<Self>) {
        let Some(client) = self.client.clone() else {
            return;
        };
        if let Some(handle) = &self.share
            && handle.update(cx, |_, w, _| w.activate_window()).is_ok()
        {
            return;
        }
        match screen::open(client, self.runtime.clone(), cx) {
            Ok(w) => self.share = Some(w),
            Err(e) => {
                self.error = Some(e.to_string());
                cx.notify();
            }
        }
    }
}
