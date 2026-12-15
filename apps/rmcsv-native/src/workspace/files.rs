use super::*;

impl Workspace {
    pub(super) fn send(&mut self, items: Vec<Submission>, cx: &mut Cx) {
        self.send_then(items, |_| {}, cx);
    }

    pub(super) fn send_then(
        &mut self,
        items: Vec<Submission>,
        on_sent: impl FnOnce(&mut App) + 'static,
        cx: &mut Cx,
    ) -> bool {
        if !self.ready_to_send(cx) {
            return false;
        }
        self.session.update(cx, |st, cx| {
            st.submit(items, vec![], self.library.parent(), on_sent, cx)
        })
    }
    fn ready_to_send(&mut self, cx: &mut Cx) -> bool {
        let session = self.session.read(cx);
        self.error = None;
        if session.writable() {
            return true;
        }
        // A second drop must not obscure a missing receipt or sync error.
        if session.notice().is_none() {
            self.error = Some(if session.status.is_some() {
                "Wait for the current sync to finish.".into()
            } else if cfg!(windows) {
                "This library is read only. Reconnect and press Ctrl+R to refresh.".into()
            } else {
                "This library is read only. Reconnect and press ⌘R to refresh.".into()
            });
        }
        cx.notify();
        false
    }

    pub(super) fn upload(&mut self, files: Vec<PathBuf>, cx: &mut Cx) {
        self.upload_to(files, self.library.parent(), cx);
    }

    pub(super) fn upload_to(&mut self, files: Vec<PathBuf>, parent: String, cx: &mut Cx) {
        self.cancel_library_open();
        if !self.ready_to_send(cx) {
            return;
        }
        let session = self.session.read(cx);
        let available = parent.is_empty()
            || session
                .library()
                .and_then(|lib| lib.find(&parent))
                .is_some_and(|doc| doc.kind == "folder" && !doc.trash && !doc.inherited_trash);
        if !available || self.library.in_trash() {
            self.error = Some("Open a writable folder to import files.".into());
            cx.notify();
            return;
        }
        self.session
            .update(cx, |st, cx| st.submit(vec![], files, parent, |_| {}, cx));
    }
    pub(super) fn import(&mut self, w: &mut Window, cx: &mut Cx) {
        if self.overlay.is_some()
            || self.session.read(cx).library().is_none()
            || (self.picker.is_some() && !self.editing)
        {
            return;
        }
        if self.editing || self.reader.is_some() {
            self.pick_pdfs(w, cx);
            return;
        }
        if !self.session.read(cx).writable() || self.library.in_trash() {
            return;
        }
        self.cancel_library_open();
        cx.notify();
        let parent = self.library.parent();
        self.choose_files(
            "Import",
            w,
            move |s, paths, _, cx| s.upload_to(paths, parent, cx),
            cx,
        );
    }

    pub(super) fn choose_files(
        &mut self,
        prompt: &'static str,
        w: &mut Window,
        on_selected: impl FnOnce(&mut Self, Vec<PathBuf>, &mut Window, &mut Cx) + 'static,
        cx: &mut Cx,
    ) {
        let generation = self.generation;
        let selection = cx.prompt_for_paths(PathPromptOptions {
            files: true,
            directories: false,
            multiple: true,
            prompt: Some(prompt.into()),
        });
        cx.spawn_in(w, async move |this, cx| {
            let result = selection
                .await
                .context("Open dialog closed unexpectedly.")
                .and_then(|r| r);
            let _ = this.update_in(cx, |s, w, cx| {
                if let Some(paths) = s.picker_result(generation, result, cx) {
                    on_selected(s, paths, w, cx);
                }
            });
        })
        .detach();
    }

    fn picker_result<T>(
        &mut self,
        generation: u64,
        result: Result<Option<T>>,
        cx: &mut Cx,
    ) -> Option<T> {
        if self.generation != generation || self.session.read(cx).generation != generation {
            return None;
        }
        match result {
            Ok(value) => value,
            Err(err) => {
                self.error = Some(err.to_string());
                cx.notify();
                None
            }
        }
    }
}
