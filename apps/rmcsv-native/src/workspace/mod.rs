mod auth;
mod clipboard;
mod commands;
mod dialogs;
mod editor;
mod exit;
mod export;
mod files;
mod ink;
mod library;
mod notice;
mod output;
mod settings;
mod sync;
mod viewer;

use crate::handwriting;
use crate::{
    protocol::{Change, Document},
    session::{Session, Submission},
    ui::{field::TextInput, *},
};
use anyhow::{Context as _, Result};
use dialogs::{Operation, Overlay, PanelFocus};
use editor::Editor;
use exit::Exit;
use gpui::{prelude::*, *};
use ink::InkSearch;
use library::LibraryView;
pub(crate) use library::go_menu;
use output::Completed;
use std::{
    collections::{HashMap, HashSet},
    path::PathBuf,
    sync::Arc,
    time::Duration,
};
use viewer::{Reader, RenderCache};

type Cx<'a> = Context<'a, Workspace>;
type Field = Entity<TextInput>;

pub struct Workspace {
    session: Entity<Session>,
    live_updates: Option<Task<()>>,
    generation: u64,
    focus: FocusHandle,
    sheet_focus: FocusHandle,
    address: Field,
    username: Field,
    password: Field,
    remember_sign_in: bool,
    signed_in: bool,
    appearance: Appearance,
    catalog_revision: u64,
    recents_revision: u64,
    search: Field,
    value: Field,
    library: LibraryView,
    reader: Option<Reader>,
    picker: Option<export::Picker>,
    previews: RenderCache,
    editor: Option<Editor>,
    editing: bool,
    overlay: Option<Overlay>,
    error: Option<String>,
    progress: Option<String>,
    work_id: u64,
    worker: Option<tokio::task::AbortHandle>,
    palette: Palette,
    confirming_exit: bool,
    pending_exit: Option<(Exit, u64)>,
    pending_output: Option<output::PendingOutput>,
    completed: Option<(Completed, Task<()>)>,
}

impl Workspace {
    pub fn new(
        session: Entity<Session>,
        doc: Option<String>,
        window: &mut Window,
        cx: &mut Cx,
    ) -> Self {
        let state = session.read(cx);
        let (generation, appearance, width) = (
            state.generation,
            state.prefs.appearance,
            state.prefs.sidebar_width,
        );
        let catalog_revision = state.revision;
        let recents_revision = state.recents_revision;
        let signed_in = state.library().is_some();
        // The signed-in file list and page grids are one tab stop each.
        let focus = cx.focus_handle().tab_stop(signed_in);
        window.focus(&focus, cx);
        let sheet_focus = cx.focus_handle();
        let mut field = |name, secret| cx.new(|cx| TextInput::new(name, secret, appearance, cx));
        let mut app = Self {
            generation,
            focus,
            sheet_focus,
            session: session.clone(),
            live_updates: None,
            remember_sign_in: false,
            signed_in,
            appearance,
            catalog_revision,
            recents_revision,
            address: field("https://your-server.example", false),
            username: field("Username", false),
            password: field("Password", true),
            search: field("Search", false),
            value: field("", false),
            library: LibraryView::new(width),
            reader: None,
            picker: None,
            previews: RenderCache::default(),
            editor: None,
            editing: false,
            overlay: None,
            error: None,
            progress: None,
            work_id: 0,
            worker: None,
            palette: appearance.palette(window),
            confirming_exit: false,
            pending_exit: None,
            pending_output: None,
            completed: None,
        };
        Self::guard_close(window, cx);
        session.update(cx, |state, cx| {
            state.index_window_visibility(
                window.window_handle().window_id(),
                window.is_visible(),
                cx,
            )
        });
        cx.on_focus_lost(window, |s, w, cx| w.focus(&s.focus, cx))
            .detach();
        cx.observe_in(&session, window, |s, _, w, cx| s.session_changed(w, cx))
            .detach();
        cx.subscribe(&session, |s, _, event: &crate::clipboard::Changed, cx| {
            let sidebar = s.signed_in && !s.library.hidden && s.reader.is_none() && !s.editing;
            if matches!(s.overlay, Some(Overlay::Clipboard(_)))
                || event.settings && matches!(s.overlay, Some(Overlay::Settings(_)))
                || event.sidebar && sidebar
            {
                cx.notify();
            }
        })
        .detach();
        cx.subscribe(
            &session,
            |s, session, event: &crate::session::IndexingChanged, cx| {
                if let Some(Overlay::Settings(panel)) = &s.overlay {
                    if panel.storage && matches!(event, crate::session::IndexingChanged::Finished) {
                        session.update(cx, |st, cx| st.measure_storage(cx));
                    }
                    cx.notify();
                }
            },
        )
        .detach();
        cx.subscribe(&session, |s, _, _: &crate::session::ClearingIndex, cx| {
            if let Some(Overlay::QuickOpen(picker)) = &mut s.overlay
                && let Some(ink) = &mut picker.ink
            {
                ink.discard_index();
            }
            s.discard_ink_results();
            cx.notify();
        })
        .detach();
        cx.subscribe(&session, Self::bookmarks_changed).detach();
        cx.observe_window_activation(window, Self::update_live_updates)
            .detach();
        cx.observe_window_visibility(window, |s, state, w, cx| {
            s.session.update(cx, |session, cx| {
                session.index_window_visibility(
                    w.window_handle().window_id(),
                    state.is_visible(),
                    cx,
                )
            });
            s.previews.visibility_changed(state.is_visible(), cx);
            if state.is_visible() {
                s.search_page_ink(cx);
                if let Some(Overlay::QuickOpen(picker)) = &mut s.overlay {
                    let input = s.value.read(cx).value().to_owned();
                    picker.sync_ink(&s.library, &s.session, &input, cx);
                }
                cx.notify();
            } else {
                s.pause_page_ink();
                if let Some(Overlay::QuickOpen(picker)) = &mut s.overlay
                    && let Some(ink) = &mut picker.ink
                {
                    ink.suspend();
                }
            }
            s.update_live_updates(w, cx);
        })
        .detach();
        cx.observe_window_appearance(window, |_, _, cx| cx.notify())
            .detach();
        cx.subscribe(&app.search, |s, _, _: &field::Edited, cx| {
            s.change_search(s.search.read(cx).value().to_owned(), cx);
        })
        .detach();
        cx.subscribe(&app.value, |s, _, _: &field::Edited, cx| {
            if let Some(Overlay::Operation(request)) = &mut s.overlay {
                request.edited(&s.library.index, s.value.read(cx).value());
            } else if let Some(Overlay::QuickOpen(picker)) = &mut s.overlay {
                let input = s.value.read(cx).value().to_owned();
                if picker.ink.is_some() {
                    picker.sync_ink(&s.library, &s.session, &input, cx);
                } else {
                    picker.search(&s.library, &input, &s.session.read(cx).prefs.recents);
                }
            }
            cx.notify();
        })
        .detach();
        for input in [&app.address, &app.username, &app.password] {
            cx.subscribe(input, |s, _, _: &field::Edited, cx| {
                let state = s.session.read(cx);
                if state.client.is_none() && !state.failed_resume && state.error.is_some() {
                    s.session.update(cx, |st, cx| {
                        st.dismiss_notice();
                        cx.notify();
                    });
                }
                if s.error.take().is_some() {
                    cx.notify();
                }
            })
            .detach();
        }
        cx.on_release(|s, cx| {
            s.cancel();
            s.previews.clear(cx)
        })
        .detach();
        app.update_live_updates(window, cx);
        app.rebuild(cx);
        if let Some(id) = doc {
            app.open_doc(id, false, cx);
        }
        app
    }

    fn cancel(&mut self) {
        if let Some(stop) = &self.pending_output {
            stop.cancel();
        }
        if let Some(worker) = self.worker.take() {
            worker.abort();
        }
        self.completed = None;
        self.work_id += 1;
        self.progress = None;
        self.error = None;
    }
    fn task<T: Send + 'static>(
        &mut self,
        label: &str,
        job: impl Future<Output = Result<T>> + Send + 'static,
        done: impl FnOnce(&mut Self, T, &mut Cx) + 'static,
        cx: &mut Cx,
    ) {
        // A new preview or import can replace a read, never an accepted
        // save or upload. Only explicit cancellation may stop a write.
        if self.pending_output.is_some() {
            return;
        }
        self.cancel();
        self.progress = Some(label.to_owned());
        let ticket = self.work_id;
        let task = self.session.read(cx).runtime.spawn(job);
        self.worker = Some(task.abort_handle());
        cx.spawn(async move |this, cx| {
            let result = task
                .await
                .context("Background operation stopped")
                .and_then(|r| r);
            let _ = this.update(cx, |s, cx| {
                if ticket != s.work_id {
                    return;
                }
                s.worker = None;
                s.progress = None;
                match result {
                    Ok(value) => done(s, value, cx),
                    Err(e) => s.error = Some(e.to_string()),
                }
                cx.notify();
            });
        })
        .detach();
        cx.notify();
    }
    fn set_appearance(&mut self, appearance: Appearance, cx: &mut Cx) {
        if self.appearance == appearance {
            return;
        }
        self.session.update(cx, |s, cx| {
            s.prefs.appearance = appearance;
            s.save_settings(cx);
            cx.notify()
        });
    }

    fn bar(
        &self,
        window: &Window,
        name: String,
        leading: impl IntoElement,
        trailing: impl IntoElement,
    ) -> Div {
        title_bar(window, name, leading, trailing, self.palette)
    }
    fn dismiss(&mut self, w: &mut Window, cx: &mut Cx) {
        let previous = match self.overlay.take() {
            Some(Overlay::Clipboard(panel) | Overlay::Settings(panel)) => panel.restore,
            Some(Overlay::QuickOpen(picker)) => {
                self.value.update(cx, |f, cx| f.set("", cx));
                if picker.ink.is_some() {
                    self.search_page_ink(cx);
                }
                picker.restore
            }
            _ => None,
        };
        w.focus(previous.as_ref().unwrap_or(&self.focus), cx);
        cx.notify();
    }
    fn browsing(&self) -> bool {
        self.signed_in && self.reader.is_none() && !self.editing && self.overlay.is_none()
    }

    fn picking(&self) -> bool {
        self.picker.is_some() && !self.editing
    }

    fn back_button(&self, title: &'static str, cx: &mut Cx) -> Stateful<Div> {
        glyph("back", "BackArrow", title, self.palette)
            .when(self.pending_output.is_some(), |s| {
                s.opacity(0.4).cursor_default()
            })
            .when(self.pending_output.is_none(), |s| {
                s.on_click(cx.listener(|s, _, w, cx| s.back(w, cx)))
            })
    }

    fn back(&mut self, w: &mut Window, cx: &mut Cx) {
        if self.overlay.is_some() {
            self.dismiss(w, cx);
            return;
        }
        // Navigation must never cancel a confirmed save. Escape and Cancel
        // remain available until the final rename.
        if self.pending_output.is_some() {
            return;
        }
        if self.editing {
            self.cancel();
            if self
                .editor
                .as_ref()
                .is_some_and(|editor| editor.untouched(cx))
            {
                self.editor = None;
            }
            self.editing = false;
            if self.reader.is_none() {
                self.previews.clear(cx);
            }
        } else if let Some(picker) = self.picker.take() {
            self.cancel();
            if picker.from_library {
                self.leave_reader(cx)
            }
        } else if self.reader.is_some() {
            self.leave_reader(cx)
        } else {
            self.history(false, cx);
        }
        w.focus(&self.focus, cx);
        cx.notify();
    }
}

impl Render for Workspace {
    fn render(&mut self, w: &mut Window, cx: &mut Cx) -> impl IntoElement {
        self.palette = self.session.read(cx).prefs.appearance.palette(w);
        self.previews.begin_frame(cx);
        let p = self.palette;
        let signed_in = self.signed_in;
        let browsing = self.browsing();
        let picking = self.picking();
        let title = if self.editing {
            "PDF tools"
        } else if let Some(r) = &self.reader {
            &r.name
        } else {
            "rmcsv"
        };
        if w.window_title() != title {
            w.set_window_title(title);
        }
        let view = if !signed_in {
            self.auth(w, cx)
        } else if self.editing {
            self.tools(w, cx)
        } else if picking {
            self.export_view(w, cx)
        } else if self.reader.is_some() {
            self.viewer(w, cx)
        } else {
            self.files_view(w, cx)
        };
        if let Some(Overlay::QuickOpen(picker)) = &mut self.overlay {
            if picker.ink.is_some() {
                if w.is_visible() {
                    let input = self.value.read(cx).value().to_owned();
                    picker.sync_ink(&self.library, &self.session, &input, cx);
                }
            } else {
                picker.refresh(
                    &self.library,
                    self.value.read(cx).value(),
                    &self.session.read(cx).prefs.recents,
                );
            }
        }
        if let Some(overlay) = &mut self.overlay {
            overlay.prepare_focus(self.session.read(cx), cx);
        }
        let overlay = self.overlay.as_ref().map(|o| self.overlay_view(o, w, cx));
        let root = div()
            .id("workspace")
            .relative()
            .size_full()
            .overflow_hidden()
            .key_context(if self.editing {
                "Workspace PDFTools"
            } else if self.reader.is_some() && !picking {
                "Workspace Reader"
            } else {
                "Workspace"
            })
            .track_focus(&self.focus)
            .when(browsing, |root| {
                root.role(Role::Group).aria_label("Library")
            })
            .font_family(".SystemUIFont")
            .text_size(px(13.))
            .text_color(rgb(p.text))
            .bg(rgb(p.bg));
        let root = self.bind_commands(root, w, cx);
        self.bind_pointer(root, cx)
            .child(view)
            .children(self.notice(cx))
            .children(overlay)
    }
}
