//! Page copying is shared by the reader and the export sheet.
use super::*;

impl Workspace {
    pub(in crate::workspace) fn copyable_page(&self) -> Option<usize> {
        if self.editing
            || self.overlay.is_some()
            || self.progress.is_some()
            || self.pending_output.is_some()
        {
            return None;
        }
        let reader = self.reader.as_ref()?;
        if let Some(picker) = &self.picker {
            if picker.whole() || picker.count() != 1 || picker.menu.is_some() {
                return None;
            }
            picker.selection.as_ref().ok()?.first()
        } else {
            (!reader.doc.pages.is_empty()).then_some(reader.page)
        }
    }

    pub(in crate::workspace) fn copy_page_button(&self, cx: &mut Cx) -> Stateful<Div> {
        let index = self.copyable_page();
        let copied = matches!(&self.completed,
            Some((Completed::CopiedPage(p), _)) if Some(*p) == index
        );
        glyph(
            "copy-page",
            if copied { "Check" } else { "Clipboard" },
            if copied {
                "Page copied"
            } else if self.picker.as_ref().is_some_and(|p| p.count() != 1) {
                "Select one page to copy"
            } else if cfg!(windows) {
                "Copy page as PNG  Ctrl+Shift+C"
            } else {
                "Copy page as PNG  ⌘⇧C"
            },
            self.palette,
        )
        .when(index.is_none(), |s| s.opacity(0.38).cursor_default())
        .when(index.is_some(), |s| {
            focusable(s, self.palette)
                .when(self.picking(), |b| b.tab_index(2))
                .on_click(cx.listener(|s, _, w, cx| {
                    w.focus(&s.focus, cx);
                    s.copy_page(cx)
                }))
        })
    }

    pub(in crate::workspace) fn copy_page(&mut self, cx: &mut Cx) {
        let Some((index, reader)) = self.copyable_page().zip(self.reader.as_ref()) else {
            return;
        };
        let doc = reader.doc.clone();
        let copy = crate::clipboard::PageCopy::begin();
        let vectors = self.previews.vectors();
        self.prepare_export(
            move |progress| {
                let check = || progress.check().and_then(|_| copy.check());
                let mut png = Vec::new();
                let (pixels, warning) = vectors.render_png_checked(&doc, index, &mut png, check)?;
                let page = crate::clipboard::Page::prepare(png, pixels, check)?;
                Ok((copy, page, warning))
            },
            move |s, (copy, page, warning), cx| {
                if let Err(error) = copy.finish(page) {
                    s.error = Some(error.to_string());
                    return;
                }
                s.error = warning.map(|message| message.to_string());
                s.confirm_output(Completed::CopiedPage(index), cx);
            },
            cx,
        );
    }
}
