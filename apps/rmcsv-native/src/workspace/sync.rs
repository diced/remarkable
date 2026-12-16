//! React to shared session changes and refresh only the active, visible window.
use super::*;

pub(super) struct LiveUpdates {
    watching: bool,
    _task: Task<()>,
}

impl Workspace {
    pub(super) fn session_changed(&mut self, w: &mut Window, cx: &mut Cx) {
        let st = self.session.read(cx);
        let appearance = st.prefs.appearance;
        let revision = st.revision;
        let recents_changed = self.recents_revision != st.recents_revision;
        self.recents_revision = st.recents_revision;
        let generation = st.generation;
        let authenticating = st.library().is_none()
            && st.client.is_none()
            && !st.failed_resume
            && st.status.is_none();
        let signed_in = st.library().is_some();
        self.apply_identity(signed_in, generation, w, cx);
        self.apply_appearance(appearance, cx);
        self.update_sign_in_focus(authenticating, w, cx);
        self.update_catalog(revision, recents_changed, cx);
        self.update_live_updates(w, cx);
        self.resume_exit(w, cx);
        cx.notify();
    }

    fn apply_identity(&mut self, signed_in: bool, generation: u64, w: &mut Window, cx: &mut Cx) {
        if self.signed_in != signed_in || self.generation != generation {
            self.signed_in = signed_in;
            self.focus = self.focus.clone().tab_stop(signed_in);
            self.remember_sign_in = false;
            self.error = None;
            for field in [&self.address, &self.username, &self.password] {
                field.update(cx, |v, cx| v.set("", cx));
            }
            w.focus(&self.focus, cx);
        }
        if self.generation != generation {
            self.live_updates = None;
            self.generation = generation;
            self.cancel();
            self.previews.clear(cx);
            self.reader = None;
            self.picker = None;
            self.editor = None;
            self.editing = false;
            self.library = LibraryView::new(0.);
            self.overlay = None;
            for field in [&self.search, &self.value] {
                field.update(cx, |v, cx| v.set("", cx));
            }
        }
    }

    fn apply_appearance(&mut self, appearance: Appearance, cx: &mut Cx) {
        if self.appearance != appearance {
            self.appearance = appearance;
            if let Some(editor) = &self.editor {
                editor.set_appearance(appearance, cx);
            }
            if let Some(find) = self.reader.as_ref().and_then(|r| r.find.as_ref()) {
                find.field
                    .update(cx, |field, cx| field.set_appearance(appearance, cx));
            }
            if let Some(picker) = &self.picker {
                picker
                    .range
                    .update(cx, |f, cx| f.set_appearance(appearance, cx));
            }
            for field in [
                &self.address,
                &self.username,
                &self.password,
                &self.search,
                &self.value,
            ] {
                field.update(cx, |f, cx| f.set_appearance(appearance, cx))
            }
        }
    }

    fn update_sign_in_focus(&self, authenticating: bool, w: &mut Window, cx: &mut Cx) {
        if authenticating && self.overlay.is_none() && self.focus.is_focused(w) {
            let field = if self.address.read(cx).value().is_empty() {
                &self.address
            } else if self.username.read(cx).value().is_empty() {
                &self.username
            } else {
                &self.password
            };
            w.focus(&field.focus_handle(cx), cx);
        } else if !self.signed_in
            && !authenticating
            && self.overlay.is_none()
            && !self.focus.is_focused(w)
        {
            w.focus(&self.focus, cx);
        }
    }

    fn update_catalog(&mut self, revision: u64, recents_changed: bool, cx: &mut Cx) {
        let session = self.session.read(cx);
        let sort_changed = self.signed_in
            && self.library.sort != session.prefs.sort_order(self.library.in_recents());
        if revision != self.catalog_revision
            || recents_changed && self.library.in_recents()
            || self.library.offline_changed(session)
        {
            if let Some(reader) = &mut self.reader
                && let Some(item) = session.library().and_then(|l| l.find(&reader.id))
            {
                reader.name.clone_from(&item.title);
            }
            self.catalog_revision = revision;
            self.rebuild(cx);
        } else if sort_changed {
            self.library.reorder(session);
        }
        if sort_changed {
            self.library.reset_sort_scroll();
        }
    }

    pub(super) fn refresh(&mut self, cx: &mut Cx) {
        self.session.update(cx, |s, cx| s.refresh(false, cx));
    }

    pub(super) fn update_live_updates(&mut self, w: &mut Window, cx: &mut Cx) {
        let state = self.session.read(cx);
        let Some(client) = state
            .live_client()
            .filter(|_| w.is_window_active() && w.is_visible())
        else {
            self.live_updates = None;
            return;
        };
        // A failed manual refresh or an unconfirmed edit may leave a healthy
        // event subscription idle forever. Retry until the head is verified.
        let watching = state.verified_online();
        if self
            .live_updates
            .as_ref()
            .is_some_and(|live| live.watching == watching)
        {
            return;
        }
        let client = client.clone();
        let runtime = state.runtime.clone();
        let session = self.session.downgrade();
        let initial = self.session.update(cx, |s, cx| {
            s.refresh(true, cx);
            s.active_refresh()
        });
        let task = cx.spawn(async move |_, cx| {
            use tokio_util::task::AbortOnDropHandle;
            if let Some(mut running) = initial {
                let _ = running.changed().await;
            }
            let mut retry = Duration::from_secs(2);
            loop {
                let client = client.clone();
                let changed = watching
                    && matches!(
                        AbortOnDropHandle::new(
                            runtime.spawn(async move { client.wait_for_change().await })
                        )
                        .await,
                        Ok(Ok(()))
                    );
                // Let a burst of commits and proposal retirements settle into
                // one read. Retry transient failures even without a new event.
                let pause = if changed {
                    Duration::from_millis(140)
                } else {
                    retry
                };
                cx.background_executor().timer(pause).await;
                let Ok(Some(mut done)) = session.update(cx, |s, cx| s.event_refresh(cx)) else {
                    cx.background_executor().timer(retry).await;
                    continue;
                };
                let verified = done.changed().await.is_ok() && *done.borrow();
                if changed && verified {
                    retry = Duration::from_secs(2);
                } else {
                    if changed {
                        cx.background_executor().timer(retry).await;
                    }
                    retry = (retry * 2).min(Duration::from_secs(60));
                }
            }
        });
        self.live_updates = Some(LiveUpdates {
            watching,
            _task: task,
        });
    }
}
