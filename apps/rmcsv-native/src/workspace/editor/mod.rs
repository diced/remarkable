//! Build a PDF from immutable source documents. Only the output order, margins
//! and note inserts belong to the draft. Editing never changes an input file.
use super::*;
use crate::documents::{self, Document as Book, Paper};
use anyhow::ensure;
use std::collections::VecDeque;

mod actions;
mod crop;
mod grid;
mod history;
mod library;
mod model;
mod panel;
mod save;
mod sources;
mod view;
use model::*;

#[derive(Clone, Copy, PartialEq, Default)]
pub(super) enum Panel {
    #[default]
    Arrange,
    Crop,
    Notes,
    Interleave,
    Marked,
    Library,
}

#[derive(Clone, Copy)]
pub(super) enum Edit {
    Undo,
    Redo,
    Remove,
    SelectAll,
    Clear,
    Keep,
    Duplicate,
    ReverseSelection,
    Move,
    Split,
    Note(Paper),
    ApplyCrop,
    ResetCrop,
    Interleave,
    ReverseBacks,
    Cycle(bool),
    Before,
    After,
    Annotated,
    AddReader(bool),
    Panel(Panel),
}

pub(super) struct Editor {
    library: library::SourceList,
    draft: Draft,
    last_version: u64,
    saved_version: u64,
    undo: VecDeque<Draft>,
    redo: Vec<Draft>,
    name: Field,
    initial_name: String,
    target: Field,
    margins: [Field; 4],
    initial_margins: Margins,
    crop_input: Result<Margins, &'static str>,
    mixed_margins: bool,
    _margin_edits: [Subscription; 4],
    interleave_sources: Vec<Arc<Source>>,
    panel: Panel,
    before: bool,
    after: bool,
    front: usize,
    back: usize,
    reverse_backs: bool,
    after_tile: Option<usize>,
    drag_revision: u64,
    grid_columns: usize,
    scroll: UniformListScrollHandle,
    sidebar: ScrollHandle,
    sidebar_groups: [FocusHandle; 3],
    reveal: Option<usize>,
    warning: Option<String>,
}

// Confirmation applies only to this draft at this revision. Crop fields
// can change before the editor commits them to a new history entry.
#[derive(PartialEq, Eq, Hash)]
pub(super) struct DraftRevision {
    id: EntityId,
    version: u64,
    crop: Option<[String; 4]>,
}

impl Editor {
    fn new(initial_name: String, appearance: Appearance, cx: &mut Cx) -> Self {
        let mut field = |label, initial: &str| {
            cx.new(|cx| {
                let mut input = TextInput::new(label, false, appearance, cx);
                input.set(initial, cx);
                input
            })
        };
        let name = field("PDF name", &initial_name);
        let target = field("Page", "");
        let margins = ["Left", "Top", "Right", "Bottom"].map(|side| field(side, "0"));
        let margin_edits = margins.each_ref().map(|input| {
            cx.subscribe(input, |s, _, _: &field::Edited, cx| {
                let Some(editor) = &mut s.editor else { return };
                // One parse per edit, shared by every visible page preview.
                editor.crop_input = editor.parse_crop(cx);
                cx.notify();
            })
        });
        Self {
            library: library::SourceList::new(appearance, cx),
            draft: Draft::default(),
            last_version: 0,
            saved_version: 0,
            undo: VecDeque::new(),
            redo: Vec::new(),
            name,
            initial_name,
            target,
            margins,
            initial_margins: [0.; 4],
            crop_input: Ok([0.; 4]),
            mixed_margins: false,
            _margin_edits: margin_edits,
            interleave_sources: Vec::new(),
            panel: Panel::Arrange,
            before: false,
            after: false,
            front: 0,
            back: 1,
            reverse_backs: false,
            after_tile: None,
            drag_revision: 0,
            grid_columns: 0,
            scroll: UniformListScrollHandle::new(),
            sidebar: ScrollHandle::new(),
            sidebar_groups: std::array::from_fn(|_| cx.focus_handle()),
            reveal: None,
            warning: None,
        }
    }

    pub(super) fn set_appearance(&self, appearance: Appearance, cx: &mut Cx) {
        for field in [&self.target, &self.name, &self.library.search]
            .into_iter()
            .chain(&self.margins)
        {
            field.update(cx, |f, cx| f.set_appearance(appearance, cx));
        }
    }

    pub(super) fn unsaved(&self) -> bool {
        if self.draft.pages.is_empty() {
            // Removing the last page can leave the only edited copy in Undo.
            return self.draft.version != self.saved_version
                && self.undo.back().is_some_and(|draft| {
                    !draft.pages.is_empty() && draft.version != self.saved_version
                });
        }
        self.draft.version != self.saved_version || self.pending_crop()
    }

    pub(super) fn unsaved_revision(&self, cx: &App) -> Option<DraftRevision> {
        self.unsaved().then(|| DraftRevision {
            id: self.name.entity_id(),
            version: self.draft.version,
            crop: self.pending_crop().then(|| {
                self.margins
                    .each_ref()
                    .map(|field| field.read(cx).value().to_owned())
            }),
        })
    }

    fn invalidate_drag(&mut self) {
        self.after_tile = None;
        self.drag_revision += 1;
    }

    fn changed(&mut self) {
        self.invalidate_drag();
        self.front = 0;
        self.back = 1;
        self.warning = None;
        self.interleave_sources.clear();
        self.panel = Panel::Arrange;
        self.reveal = self.draft.cursor;
    }

    // A visit to PDF tools without edits should never tie the next book
    // to the previous book's pages. Keep drafts with edits or redo history.
    pub(super) fn untouched(&self, cx: &App) -> bool {
        self.last_version == 0
            && self.name.read(cx).value() == self.initial_name
            && !self.pending_crop()
    }

    fn append(&mut self, sheets: Vec<Sheet>) -> Result<()> {
        ensure!(!sheets.is_empty(), "This document has no pages to add.");
        self.source_room(&sheets)?;
        let next = self
            .draft
            .with_inserted(self.draft.pages.len(), sheets.into_iter())?;
        self.replace(next);
        Ok(())
    }

    fn add(&mut self, sources: Vec<Arc<Source>>) -> Result<()> {
        let count = sources.iter().map(|src| src.doc.pages.len()).sum::<usize>();
        check_page_count(count + self.draft.pages.len())?;
        let mut sheets = Vec::with_capacity(count);
        for src in sources {
            sheets.extend((0..src.doc.pages.len()).map(|i| Sheet::new(&src, i)));
        }
        self.append(sheets)
    }
}

impl Workspace {
    fn reader_sheets(&self, all: bool) -> Result<(Vec<Sheet>, usize)> {
        let reader = self.reader.as_ref().context("Open a document first.")?;
        let pages: Vec<_> = if all {
            (0..reader.doc.pages.len()).collect()
        } else if let Some(picker) = &self.picker {
            picker.selected_pages()
        } else {
            vec![reader.page]
        };
        ensure!(!pages.is_empty(), "Select pages to edit.");
        ensure!(
            pages.len() <= MAX_PAGES,
            "Select at most 20,000 pages to edit."
        );
        ensure!(
            pages.iter().all(|&i| i < reader.doc.pages.len()),
            "This page is unavailable."
        );
        let focus = pages.binary_search(&reader.page).unwrap_or(0);
        let source = Arc::new(Source {
            origin: Some((reader.id.clone(), reader.content_revision)),
            name: reader.name.clone(),
            doc: self
                .editor
                .as_ref()
                .and_then(|editor| editor.cached_book(&reader.id, reader.content_revision))
                .unwrap_or_else(|| reader.doc.clone()),
        });
        Ok((
            pages
                .into_iter()
                .map(|page| Sheet::new(&source, page))
                .collect(),
            focus,
        ))
    }

    pub(super) fn pdf_tools_button(&self, cx: &mut Cx) -> Stateful<Div> {
        let hint = if self.editor.is_some() {
            "Resume PDF draft"
        } else {
            "PDF tools"
        };
        let enabled = self.progress.is_none() && self.pending_output.is_none();
        self.toolbar_button(
            glyph("pdf-tools", "Sheets", hint, self.palette),
            enabled,
            cx,
            |s, w, cx| {
                w.focus(&s.focus, cx);
                s.start_tools(cx);
            },
        )
    }

    pub(super) fn start_tools(&mut self, cx: &mut Cx) {
        if self.progress.is_some() || self.pending_output.is_some() || self.overlay.is_some() {
            return;
        }
        self.enter_tools(cx);
    }

    fn enter_tools(&mut self, cx: &mut Cx) {
        if self.editor.is_none() {
            let reader = self.reader.as_ref().filter(|r| !r.doc.pages.is_empty());
            let name = reader.map_or_else(
                || "Combined".to_owned(),
                |r| format!("{} copy", export::file_stem(&r.name)),
            );
            let mut editor = Editor::new(name, self.session.read(cx).prefs.appearance, cx);
            if reader.is_some() {
                let (sheets, index) = match self.reader_sheets(self.picker.is_none()) {
                    Ok(seed) => seed,
                    Err(err) => {
                        self.error = Some(err.to_string());
                        cx.notify();
                        return;
                    }
                };
                editor.draft.pages = sheets;
                editor.draft.pick(index, Modifiers::default());
                editor.reveal = Some(index);
            }
            self.editor = Some(editor);
        }
        self.error = None;
        self.editing = true;
        self.pause_page_ink();
        cx.notify();
    }

    // A typed crop belongs to the selection that was visible while typing.
    // Validate it before changing that selection, even on drag or import.
    pub(super) fn pick_pdfs(&mut self, w: &mut Window, cx: &mut Cx) {
        if self.progress.is_some() || self.pending_output.is_some() {
            return;
        }
        let ticket = self.work_id;
        self.choose_files(
            "Add PDFs",
            w,
            move |s, paths, w, cx| {
                if s.work_id == ticket {
                    s.add_pdfs(paths, w, cx);
                }
            },
            cx,
        );
    }
}
