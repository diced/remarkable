use super::*;
use tokio_util::task::TaskTracker;

#[derive(Clone, Copy, PartialEq)]
pub(super) enum Exit {
    Close,
    Quit,
    SignOut,
    DiscardDraft,
}

fn workspaces(cx: &App) -> impl Iterator<Item = WindowHandle<Workspace>> {
    cx.windows()
        .into_iter()
        .filter_map(|w| w.downcast::<Workspace>())
}

// Leave the UI responsive during a confirmed file write or account removal.
// Ordinary network requests and preview renders never delay shutdown.
fn quit_when_idle(finalizers: TaskTracker, last_window: bool, cx: &mut App) {
    if finalizers.is_empty() {
        if !last_window || cx.windows().is_empty() {
            cx.quit();
        }
        return;
    }
    finalizers.close();
    cx.spawn(async move |cx| {
        finalizers.wait().await;
        cx.update(|cx| quit_when_idle(finalizers, last_window, cx));
    })
    .detach();
}

impl Workspace {
    pub(crate) fn bind_quit(session: &Entity<Session>, cx: &mut App) {
        let finalizers = session.read(cx).finalizers.clone();
        let owner = session.clone();
        cx.on_window_closed(move |cx, id| {
            // Closing Screen Share during sign-out can happen inside a
            // session update. Wait until all window borrows are released.
            let owner = owner.clone();
            cx.defer(move |cx| {
                if workspaces(cx).next().is_some() {
                    owner.update(cx, |session, cx| {
                        session.index_window_visibility(id, false, cx)
                    });
                    return;
                }
                owner.update(cx, |session, _| session.suspend_library());
                if !cx.windows().is_empty() {
                    return;
                }
                let session = owner.read(cx);
                if !session.clipboard.menu_bar {
                    quit_when_idle(session.finalizers.clone(), true, cx);
                } else {
                    #[cfg(windows)]
                    if cx.graphical_environment().is_some() {
                        cx.request_windowing(WindowingRequest::Headless).detach();
                    }
                }
            });
        })
        .detach();
        cx.on_action(move |_: &crate::Quit, cx| Self::quit(finalizers.clone(), cx));
    }

    pub(crate) fn quit(finalizers: TaskTracker, cx: &mut App) {
        // During keyboard dispatch the current window isn't in App::windows.
        cx.defer(move |cx| {
            let window = workspaces(cx)
                .find(|w| w.read(cx).is_ok_and(|s| s.unsaved()))
                .or_else(|| {
                    workspaces(cx).find(|w| w.read(cx).is_ok_and(|s| s.session.read(cx).saving()))
                });
            if let Some(window) = window {
                cx.activate(true);
                let _ = window.update(cx, |s, w, cx| {
                    w.activate_window();
                    s.request_exit(Exit::Quit, w, cx);
                });
            } else {
                quit_when_idle(finalizers, false, cx);
            }
        });
    }

    fn unsaved(&self) -> bool {
        self.editor.as_ref().is_some_and(Editor::unsaved)
    }

    fn discarded_edits(
        &self,
        action: Exit,
        w: &Window,
        cx: &App,
    ) -> HashSet<editor::DraftRevision> {
        let revision = |s: &Self| s.editor.as_ref()?.unsaved_revision(cx);
        let mut drafts: HashSet<_> = revision(self).into_iter().collect();
        if matches!(action, Exit::Quit | Exit::SignOut) {
            drafts.extend(
                workspaces(cx)
                    .filter(|other| other.window_id() != w.window_handle().window_id())
                    .filter_map(|other| revision(other.read(cx).ok()?)),
            );
        }
        drafts
    }

    pub(super) fn guard_close(w: &Window, cx: &mut Cx) {
        let this = cx.weak_entity();
        w.on_window_should_close(cx, move |w, cx| {
            this.update(cx, |s, cx| {
                if !s.unsaved() && !s.wait_for_writes(Exit::Close, w, cx) {
                    return true;
                }
                s.request_exit(Exit::Close, w, cx);
                false
            })
            .unwrap_or(true)
        });
    }

    fn wait_for_writes(&self, action: Exit, w: &Window, cx: &App) -> bool {
        if self.pending_output.is_some() {
            return true;
        }
        if !self.session.read(cx).saving() || action == Exit::DiscardDraft {
            return false;
        }
        // While importing, extra library windows can close independently.
        action != Exit::Close
            || !cx.windows().iter().any(|other| {
                other.window_id() != w.window_handle().window_id()
                    && other.downcast::<Workspace>().is_some()
            })
    }

    pub(super) fn resume_exit(&mut self, w: &mut Window, cx: &mut Cx) {
        let Some((action, failures)) = self.pending_exit else {
            return;
        };
        let state = self.session.read(cx);
        if state.failed_writes != failures {
            // Leave the window open with the original error or cancelled save dialog.
            self.pending_exit = None;
        } else if !state.saving() {
            self.pending_exit = None;
            self.request_exit(action, w, cx);
        }
    }

    pub(super) fn request_exit(&mut self, action: Exit, w: &mut Window, cx: &mut Cx) {
        if self.confirming_exit {
            return;
        }
        if self.wait_for_writes(action, w, cx) {
            self.pending_exit = Some((action, self.session.read(cx).failed_writes));
            cx.notify();
            return;
        }
        let edits = self.discarded_edits(action, w, cx);
        let (message, detail, action_title) = if edits.is_empty() {
            let state = self.session.read(cx);
            let forgetting = action == Exit::SignOut
                && state.library().is_none()
                && (state.failed_resume || state.remember);
            if !forgetting {
                self.finish_exit(action, w, cx);
                return;
            }
            (
                "Forget your saved sign-in?",
                "This also clears offline copies and reading positions on this computer. Your tablet and server keep their files.",
                "Forget Sign-In",
            )
        } else {
            let discard = match action {
                Exit::DiscardDraft => "Discard Draft",
                Exit::Close => "Discard and Close",
                Exit::Quit => "Discard and Quit",
                Exit::SignOut => "Discard and Sign Out",
            };
            let message = if edits.len() > usize::from(self.unsaved()) {
                "Discard unsaved PDF edits in all windows?"
            } else {
                "Discard unsaved PDF edits?"
            };
            (
                message,
                "Your original documents will stay unchanged.",
                discard,
            )
        };
        self.confirming_exit = true;
        let generation = self.generation;
        let response = w.prompt(
            PromptLevel::Warning,
            message,
            Some(detail),
            &[
                PromptButton::cancel("Cancel"),
                PromptButton::new(action_title),
            ],
            cx,
        );
        cx.spawn_in(w, async move |this, cx| {
            let confirmed = matches!(response.await, Ok(1));
            let _ = this.update_in(cx, |s, w, cx| {
                s.confirming_exit = false;
                if confirmed && s.generation == generation {
                    // Other windows remain editable while this sheet is open.
                    if s.wait_for_writes(action, w, cx)
                        || !s.discarded_edits(action, w, cx).is_subset(&edits)
                    {
                        s.request_exit(action, w, cx);
                    } else {
                        s.finish_exit(action, w, cx);
                    }
                }
            });
        })
        .detach();
    }

    fn finish_exit(&mut self, action: Exit, w: &mut Window, cx: &mut Cx) {
        match action {
            Exit::DiscardDraft => {
                self.cancel();
                self.editor = None;
                self.previews.clear(cx);
                self.editing = false;
                self.search_page_ink(cx);
                w.focus(&self.focus, cx);
                cx.notify();
            }
            Exit::Close => w.remove_window(),
            Exit::Quit => quit_when_idle(self.session.read(cx).finalizers.clone(), false, cx),
            Exit::SignOut => self.session.update(cx, |st, cx| st.logout(cx)),
        }
    }
}
