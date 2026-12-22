//! The range field, previews, review list and encoder share one selection.
//! Keep the opened document pinned while the library refreshes in the background.
mod controls;
mod copy;
mod format;
mod grid;
mod history;
mod save;
mod selection;
mod toolbar;

use super::*;
use crate::{
    documents::{Document as Book, Format},
    ui::field::Edited,
};
use grid::Grid;
use selection::Selection;

// Core deduplicates warnings for the whole export. Preserve each distinct
// omission for both the save notice and the PDF editor sidebar.
pub(super) fn export_warnings(warnings: Vec<String>) -> Option<String> {
    (!warnings.is_empty()).then(|| warnings.join(" "))
}

pub(super) fn file_stem(title: &str) -> String {
    let title = title.trim();
    let stem = match title.rsplit_once('.') {
        Some((base, ext))
            if ["pdf", "epub", "rmdoc"]
                .iter()
                .any(|e| e.eq_ignore_ascii_case(ext)) =>
        {
            base
        }
        _ => title,
    };
    let clean = output::suggested_name(stem);
    clean[..clean.floor_char_boundary(200)].to_owned()
}

#[derive(Clone, Copy, PartialEq)]
enum Preset {
    All,
    Current,
    Annotated,
    Bookmarked,
    Custom,
}

impl Preset {
    fn supports_neighbors(self) -> bool {
        matches!(self, Self::Annotated | Self::Bookmarked)
    }
}

pub(super) struct Picker {
    pub(super) from_library: bool,
    pub(super) range: Field,
    _edits: Subscription,
    doc: Arc<Book>,
    current: usize,
    selection: Result<Selection, selection::RangeError>,
    history: history::History,
    preset: Preset,
    bookmarks: Selection,
    search_warning: Option<String>,
    before: bool,
    after: bool,
    formats: Vec<(Format, &'static str)>,
    format: usize,
    format_focus: FocusHandle,
    pub(super) menu: Option<usize>,
    // Cursor and anchor are always document indices, even when reviewing a subset.
    cursor: usize,
    anchor: usize,
    // Every Shift extension uses the same snapshot and add/remove intent.
    // Shortening a range restores unrelated pages to their original state.
    extension: Option<(Selection, bool)>,
    keyboard: bool,
    review: Option<Arc<[usize]>>,
    scroll: UniformListScrollHandle,
    grid: Option<Grid>,
    reveal: bool,
    scale: usize,
    saved: bool,
}

impl Picker {
    fn new(
        r: &Reader,
        bookmarks: Selection,
        from_library: bool,
        appearance: Appearance,
        cx: &mut Cx,
    ) -> Option<Self> {
        let doc = r.doc.clone();
        let current = r.page;
        let mut formats = vec![];
        if !doc.pages.is_empty() {
            formats.extend([
                (Format::Pdf, "Combined PDF"),
                (Format::PdfZip, "Individual PDFs (ZIP)"),
                (Format::Png, "PNG images"),
                (Format::Svg, "SVG images"),
            ]);
        }
        if doc.has_original_pdf() {
            formats.push((Format::OriginalPdf, "Original PDF"))
        }
        if doc.has_epub() {
            formats.push((Format::Epub, "Original EPUB"))
        }
        if doc.has_archive() {
            formats.push((Format::Rmdoc, "Native .rmdoc"))
        }
        if formats.is_empty() {
            return None;
        }
        let range = cx.new(|cx| {
            let mut field = TextInput::new("1, 3-7, 9", false, appearance, cx);
            field.select_text((current + 1).to_string(), cx);
            field
        });
        let edits = cx.subscribe(&range, |s, field, _: &Edited, cx| {
            if let Some(picker) = &mut s.picker {
                let input = field.read(cx);
                picker.type_range(input.value(), input.caret());
                cx.notify();
            }
        });
        Some(Self {
            from_library,
            range,
            _edits: edits,
            doc,
            current,
            selection: Ok(Selection::single(current)),
            history: history::History::default(),
            preset: Preset::Current,
            bookmarks,
            search_warning: None,
            before: false,
            after: false,
            formats,
            format: 0,
            format_focus: cx.focus_handle().tab_stop(true),
            menu: None,
            cursor: current,
            anchor: current,
            extension: None,
            keyboard: false,
            review: None,
            scroll: UniformListScrollHandle::new(),
            grid: None,
            reveal: true,
            scale: grid::DEFAULT_SCALE,
            saved: false,
        })
    }
    fn whole(&self) -> bool {
        matches!(
            self.formats[self.format].0,
            Format::OriginalPdf | Format::Epub | Format::Rmdoc
        )
    }
    fn count(&self) -> usize {
        self.selection.as_ref().map_or(0, Selection::len)
    }
    pub(super) fn selected_pages(&self) -> Vec<usize> {
        self.selection
            .as_ref()
            .map(Selection::indices)
            .unwrap_or_default()
    }
}

impl Workspace {
    pub(super) fn export(&mut self, w: &mut Window, cx: &mut Cx) {
        if self.overlay.is_some() || self.progress.is_some() {
            return;
        }
        if self.editing {
            return self.save_pdf(false, cx);
        }
        if self.picker.is_some() {
            return self.run_export(w, cx);
        }
        if self.reader.is_some() {
            w.focus(&self.focus, cx);
            self.open_picker(false, cx)
        } else if let Some(item) = self.library.single_selected()
            && item.kind != "folder"
        {
            self.load_doc(item.id.clone(), false, true, cx)
        }
    }
    pub(super) fn open_picker(&mut self, from_library: bool, cx: &mut Cx) {
        let Some(r) = &self.reader else { return };
        // Opening Export snapshots the selection. Edits in another reader
        // window should never change what the user is about to save.
        let prefs = &self.session.read(cx).prefs;
        let bookmarks = Selection::from_pages(prefs.bookmarked_pages(&r.id, &r.doc.pages));
        self.picker = Picker::new(r, bookmarks, from_library, self.appearance, cx);
        if self.picker.is_some() {
            self.pause_page_ink();
        }
        self.error = self
            .picker
            .is_none()
            .then(|| "This document has no exportable pages or original file yet.".into());
        cx.notify();
    }
    pub(super) fn export_matches(&mut self, w: &mut Window, cx: &mut Cx) {
        if self.overlay.is_some()
            || self.progress.is_some()
            || self.editing
            || self.picker.is_some()
        {
            return;
        }
        let Some(reader) = &self.reader else { return };
        let Some(find) = &reader.find else {
            return;
        };
        if find.busy() {
            return;
        }
        let warning = find.coverage_warning().map(str::to_owned);
        let Some(selected) = Selection::from_matches(find.matching_pages(), reader.doc.pages.len())
        else {
            self.error = Some("The document changed. Search again before exporting.".into());
            cx.notify();
            return;
        };
        if selected.len() == 0 {
            return;
        }
        self.open_picker(false, cx);
        if let Some(picker) = &mut self.picker {
            picker.begin_selection(Preset::Custom);
            picker.sync_range(selected, cx);
            picker.search_warning = warning;
            picker.toggle_review();
            w.focus(&self.focus, cx);
        }
    }

    // Keep the old picker intact if a reload fails. When only metadata changed,
    // the existing range and review grid still refer to the same sheets.
    pub(super) fn reloaded_archive(&mut self, same_pages: bool, cx: &mut Cx) {
        let (Some(picker), Some(reader)) = (&mut self.picker, &self.reader) else {
            return;
        };
        if same_pages && reader.doc.has_archive() {
            picker.doc = reader.doc.clone();
            picker.saved = false;
            return;
        }
        let from_library = picker.from_library;
        self.open_picker(from_library, cx);
        if let Some(picker) = &mut self.picker {
            if let Some(index) = picker.formats.iter().position(|(f, _)| *f == Format::Rmdoc) {
                picker.set_format(index);
            } else {
                self.error = Some("A native archive is unavailable for this version.".into());
            }
        }
    }

    pub(super) fn select_all_pages(&mut self, w: &mut Window, cx: &mut Cx) {
        if let Some(picker) = &mut self.picker
            && !picker.whole()
            && picker.menu.is_none()
            && self.progress.is_none()
        {
            picker.apply(Preset::All, cx);
            w.focus(&self.focus, cx);
            cx.notify();
        }
    }
    fn can_edit_selection(&self) -> bool {
        !self.editing
            && self.overlay.is_none()
            && self.progress.is_none()
            && self.pending_output.is_none()
            && self.picker.as_ref().is_some_and(|picker| {
                !picker.whole()
                    && picker.menu.is_none()
                    && (self.editor.is_some() || picker.count() > 0)
            })
    }

    pub(super) fn export_key(&mut self, e: &KeyDownEvent, w: &mut Window, cx: &mut Cx) {
        let key = e.keystroke.key.as_str();
        if e.keystroke.modifiers.platform {
            return;
        }
        let Some(picker) = &mut self.picker else {
            return;
        };
        let range = picker.range.focus_handle(cx);
        let on_format = picker.format_focus.is_focused(w);
        let on_grid = self.focus.is_focused(w);
        let shift = e.keystroke.modifiers.shift;
        if let Some(index) = picker.menu {
            match key {
                "home" => picker.menu = Some(0),
                "end" => picker.menu = Some(picker.formats.len() - 1),
                "up" => picker.menu = Some(index.saturating_sub(1)),
                "down" => picker.menu = Some((index + 1).min(picker.formats.len() - 1)),
                "enter" | "space" => picker.set_format(index),
                "escape" | "tab" => picker.menu = None,
                _ => return,
            }
            if picker.menu.is_none() {
                w.focus(&picker.format_focus, cx);
            }
        } else if key == "escape" {
            if self.progress.is_some() {
                self.cancel()
            } else if !on_grid {
                picker.focus_grid();
                w.focus(&self.focus, cx)
            } else if picker.review.is_some() {
                picker.toggle_review()
            } else {
                self.back(w, cx)
            }
        } else if self.progress.is_some() {
            return;
        } else if key == "tab" {
            // Traverse the controls actually rendered for this format and
            // selection. The grid remains one stop, regardless of page count.
            if shift {
                w.focus_prev(cx);
            } else {
                w.focus_next(cx);
            }
            if self.focus.is_focused(w) {
                picker.focus_grid();
            }
        } else if on_format {
            if !matches!(key, "enter" | "space" | "up" | "down") {
                return;
            }
            picker.menu = Some(picker.format);
            // Route the next key to the menu and suppress the button's
            // automatic click on key-up.
            w.focus(&self.focus, cx);
        } else if !on_grid && !range.is_focused(w) {
            // GPUI activates focused buttons on key-up.
            return;
        } else if key == "enter" {
            self.run_export(w, cx)
        } else if picker.whole() || range.is_focused(w) {
            return;
        } else if key == "space" {
            picker.choose(picker.keyboard_page(), shift, true, cx);
        } else {
            let previous = (shift && picker.review.is_none()).then(|| picker.keyboard_page());
            if !picker.move_cursor(key) {
                return;
            }
            if let Some(previous) = previous {
                if picker.cursor != previous {
                    picker.choose(picker.cursor, true, true, cx);
                }
            } else {
                picker.extension = None;
                picker.anchor = picker.cursor;
            }
        }
        cx.stop_propagation();
        cx.notify();
    }
}
