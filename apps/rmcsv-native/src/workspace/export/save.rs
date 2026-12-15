//! Keep the requested document and selection stable until the write finishes.
use super::*;

impl Workspace {
    pub(super) fn run_export(&mut self, w: &mut Window, cx: &mut Cx) {
        let (Some(picker), Some(reader)) = (&mut self.picker, &self.reader) else {
            return;
        };
        if self.progress.is_some()
            || self.pending_output.is_some()
            || picker.menu.is_some()
            || (!picker.whole() && picker.count() == 0)
        {
            return;
        }
        w.focus(&self.focus, cx);
        if picker.formats[picker.format].0 == Format::Rmdoc && reader.updated(self.session.read(cx))
        {
            let ticket = self.work_id;
            let picker_id = picker.range.entity_id();
            let response = w.prompt(
                PromptLevel::Info,
                "A newer version of this notebook is available.",
                Some("Reload to include the latest synced changes, or export the version you opened."),
                &[
                    PromptButton::cancel("Cancel"),
                    PromptButton::new("Export Open Version"),
                    PromptButton::new("Reload"),
                ],
                cx,
            );
            cx.spawn(async move |this, cx| {
                let Ok(choice @ (1 | 2)) = response.await else {
                    return;
                };
                let _ = this.update(cx, |s, cx| {
                    if s.work_id != ticket
                        || s.picker.as_ref().is_none_or(|p| {
                            p.range.entity_id() != picker_id
                                || p.formats[p.format].0 != Format::Rmdoc
                        })
                    {
                        return;
                    }
                    if choice == 1 {
                        s.save_selection(cx);
                    } else if let Some(r) = &s.reader {
                        s.open_doc(r.id.clone(), r.quick, cx);
                    }
                });
            })
            .detach();
            return;
        }
        self.save_selection(cx);
    }

    fn save_selection(&mut self, cx: &mut Cx) {
        let (Some(picker), Some(reader)) = (&mut self.picker, &self.reader) else {
            return;
        };
        let format = picker.formats[picker.format].0;
        let selection = picker.selection.clone();
        let pages = if picker.whole() {
            vec![]
        } else {
            picker.selected_pages()
        };
        let doc = picker.doc.clone();
        let title = file_stem(&reader.name);
        let name = match format {
            Format::PdfZip => format!("{title}-pdf"),
            Format::Png | Format::Svg if pages.len() == 1 => {
                let digits = doc.pages.len().to_string().len();
                format!("{title}-p{:0digits$}", pages[0] + 1)
            }
            Format::Png => format!("{title}-png"),
            Format::Svg => format!("{title}-svg"),
            _ => title.clone(),
        };
        picker.saved = false;
        let extension = format.extension(pages.len());
        self.save_export(
            format!("{name}.{extension}"),
            move |writer, progress| {
                Ok(doc
                    .export_to_checked(format, &pages, &title, writer, progress.report(), || {
                        progress.check()
                    })?
                    .warnings)
            },
            move |s, warnings, cx| {
                s.error = export_warnings(warnings);
                if let Some(picker) = &mut s.picker
                    && picker.formats[picker.format].0 == format
                    && (picker.whole() || selection == picker.selection)
                {
                    picker.saved = true;
                    cx.notify();
                }
            },
            cx,
        );
    }
}
