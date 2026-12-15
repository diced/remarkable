use super::*;

fn assemble(
    sheets: &[Sheet],
    writer: impl std::io::Write,
    limit: usize,
    progress: &output::Progress,
) -> Result<Vec<String>> {
    let output = sheets.iter().map(Sheet::output).collect::<Vec<_>>();
    let info = documents::assemble_to_checked(&output, writer, limit, progress.report(), || {
        progress.check()
    })?;
    Ok(info.warnings)
}

impl Workspace {
    pub(in crate::workspace) fn save_pdf(&mut self, send: bool, cx: &mut Cx) {
        if !self.editing
            || self.progress.is_some()
            || self.pending_output.is_some()
            || self.overlay.is_some()
            || (send && (!self.session.read(cx).writable() || self.library.in_trash()))
        {
            return;
        }
        let Some(editor) = &mut self.editor else {
            return;
        };
        if editor.draft.pages.is_empty() {
            return;
        }
        if send && let Err(error) = self.session.read(cx).check_capacity(1) {
            self.error = Some(error.to_string());
            cx.notify();
            return;
        }
        let mut name = editor.name.read(cx).value().trim().to_string();
        if name.to_ascii_lowercase().ends_with(".pdf") {
            name.truncate(name.len() - 4);
            name = name.trim().to_string();
        }
        if name.is_empty() || name.contains(['/', '\\', ':']) || name.chars().any(char::is_control)
        {
            self.error = Some("Enter a valid PDF name.".into());
            cx.notify();
            return;
        }
        if editor.commit_crop(cx).is_err() {
            cx.notify();
            return;
        }
        let pages = editor.draft.pages.clone();
        let version = editor.draft.version;
        let identity = editor.name.entity_id();
        let show_warnings = move |s: &mut Workspace, warnings| {
            if let Some(editor) = &mut s.editor
                && editor.name.entity_id() == identity
                && editor.draft.version == version
            {
                editor.warning = export::export_warnings(warnings);
            }
        };
        let saved = move |s: &mut Workspace, cx: &mut Cx| {
            if let Some(editor) = &mut s.editor
                && editor.name.entity_id() == identity
            {
                editor.saved_version = version;
                let result = if send {
                    Completed::QueuedPdf(version)
                } else {
                    Completed::SavedPdf(version)
                };
                if editor.draft.version == version {
                    s.confirm_output(result, cx);
                }
            }
        };
        if !send {
            let stem = name.floor_char_boundary(251);
            self.save_export(
                format!("{}.pdf", &name[..stem]),
                move |writer, progress| assemble(&pages, writer, usize::MAX, progress),
                move |s, warnings, cx| {
                    show_warnings(s, warnings);
                    saved(s, cx);
                },
                cx,
            );
            return;
        }
        let change = Change::Upload {
            name,
            parent: self.library.parent(),
            format: "pdf".into(),
        };
        if let Err(error) = change.validate(true) {
            self.error = Some(error.to_string());
            cx.notify();
            return;
        }
        self.prepare_upload(
            move |progress| {
                let mut bytes = Vec::new();
                let warnings = assemble(&pages, &mut bytes, crate::protocol::MAX_UPLOAD, progress)?;
                Ok((bytes, warnings))
            },
            move |s, (bytes, warnings), cx| {
                show_warnings(s, warnings);
                if !s.session.read(cx).writable() {
                    s.error = Some("Sync is unavailable. The draft is still open.".into());
                    return false;
                }
                let owner = cx.weak_entity();
                s.send_then(
                    vec![(change, Some(bytes))],
                    move |cx| {
                        let _ = owner.update(cx, saved);
                    },
                    cx,
                )
            },
            cx,
        );
    }
}
