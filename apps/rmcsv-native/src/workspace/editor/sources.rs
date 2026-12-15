//! Local PDFs and library revisions that supply pages to an editable draft.
use super::*;
use std::io::Read;
use tokio_util::sync::CancellationToken;

const SOURCE_LIMIT: usize = 256 << 20;
const LIMIT_MESSAGE: &str = "Choose up to 256 MiB of source files per draft.";

impl Editor {
    // Count shared buffers once, even for a split page or a repeated book.
    // A reader may already have a large book open. Editing it needs no copy.
    pub(super) fn source_room(&self, additions: &[Sheet]) -> Result<usize> {
        let mut seen = HashSet::new();
        let mut remaining = SOURCE_LIMIT;
        for source in source_runs(&self.draft.pages) {
            let doc = &source.doc;
            if seen.insert(Arc::as_ptr(doc)) {
                remaining = remaining.saturating_sub(doc.source_bytes());
            }
        }
        for source in source_runs(additions) {
            let doc = &source.doc;
            if seen.insert(Arc::as_ptr(doc)) {
                remaining = remaining
                    .checked_sub(doc.source_bytes())
                    .context(LIMIT_MESSAGE)?;
            }
        }
        Ok(remaining)
    }

    pub(super) fn cached_book(&self, id: &str, revision: u64) -> Option<Arc<Book>> {
        std::iter::once(&self.draft)
            .chain(self.undo.iter().rev())
            .chain(self.redo.iter().rev())
            .flat_map(|draft| source_runs(&draft.pages))
            .find(|s| {
                s.origin
                    .as_ref()
                    .is_some_and(|(key, rev)| key == id && *rev == revision)
            })
            .map(|s| s.doc.clone())
    }
}

fn read_pdfs(
    paths: Vec<PathBuf>,
    mut remaining: usize,
    mut pages: usize,
    stop: CancellationToken,
) -> Result<Vec<Arc<Source>>> {
    let check = || {
        ensure!(!stop.is_cancelled(), "Opening cancelled.");
        Ok(())
    };
    let mut inputs = Vec::new();
    for path in paths {
        check()?;
        let metadata = path.metadata()?;
        ensure!(
            metadata.is_file() && metadata.len() > 0,
            "Choose nonempty PDF files."
        );
        let length = usize::try_from(metadata.len())?;
        remaining = remaining.checked_sub(length).context(LIMIT_MESSAGE)?;
        let mut file = std::fs::File::open(&path)?;
        let mut bytes = vec![0; length];
        for chunk in bytes.chunks_mut(1 << 20) {
            check()?;
            file.read_exact(chunk)?;
        }
        ensure!(
            file.read(&mut [0])? == 0,
            "The PDF changed while opening. Try again."
        );
        let doc = Book::local_pdf_checked(bytes, check)?;
        pages += doc.pages.len();
        check_page_count(pages)?;
        let name = path
            .file_stem()
            .context("Invalid PDF name.")?
            .to_string_lossy()
            .into_owned();
        inputs.push(Arc::new(Source {
            origin: None,
            name,
            doc: Arc::new(doc),
        }));
    }
    Ok(inputs)
}

impl Workspace {
    pub(in crate::workspace) fn add_pdfs(
        &mut self,
        paths: Vec<PathBuf>,
        w: &mut Window,
        cx: &mut Cx,
    ) {
        if paths.is_empty()
            || self.progress.is_some()
            || self.pending_output.is_some()
            || self.overlay.is_some()
        {
            return;
        }
        if paths.iter().any(|p| {
            p.extension()
                .is_none_or(|ext| !ext.eq_ignore_ascii_case("pdf"))
        }) {
            self.error = Some("Choose PDF files.".into());
            cx.notify();
            return;
        }
        // This window can retain a draft even after the reader switches books.
        // Name the destination before a drop or Import edits a hidden draft.
        if !self.editing
            && let Some(editor) = &self.editor
        {
            let name = editor.name.read(cx).value().trim();
            let name = if name.is_empty() { "Untitled" } else { name };
            let ticket = self.work_id;
            let draft = editor.name.entity_id();
            let prompt = w.prompt(
                PromptLevel::Info,
                &format!("Add PDFs to the existing draft “{name}”?"),
                Some("This appends to the draft in this window. To start a separate draft, open a new window."),
                &[PromptButton::cancel("Cancel"), PromptButton::new("Add to Draft")],
                cx,
            );
            cx.spawn(async move |this, cx| {
                if matches!(prompt.await, Ok(1)) {
                    let _ = this.update(cx, |s, cx| {
                        if ticket == s.work_id
                            && s.editor
                                .as_ref()
                                .is_some_and(|e| e.name.entity_id() == draft)
                        {
                            s.append_pdfs(paths, cx);
                        }
                    });
                }
            })
            .detach();
            return;
        }
        self.append_pdfs(paths, cx);
    }

    fn append_pdfs(&mut self, paths: Vec<PathBuf>, cx: &mut Cx) {
        if self.editing && !self.finish_crop(cx) {
            return;
        }
        let (remaining, count) = if let Some(editor) = &self.editor {
            (
                editor.source_room(&[]).unwrap_or(0),
                editor.draft.pages.len(),
            )
        } else if let Some(reader) = self.reader.as_ref().filter(|r| !r.doc.pages.is_empty()) {
            (
                SOURCE_LIMIT.saturating_sub(reader.doc.source_bytes()),
                reader.doc.pages.len(),
            )
        } else {
            (SOURCE_LIMIT, 0)
        };
        self.task(
            "Opening PDFs…",
            async move {
                let stop = CancellationToken::new();
                let _cancel = stop.clone().drop_guard();
                tokio::task::spawn_blocking(move || read_pdfs(paths, remaining, count, stop))
                    .await?
            },
            |s, sources, cx| {
                if !s.editing {
                    // Settings can open while files are being read. Finish this
                    // accepted import underneath the sheet without moving focus.
                    s.enter_tools(cx);
                }
                if !s.editing || !s.finish_crop(cx) {
                    return;
                }
                let Some(editor) = &mut s.editor else { return };
                let name = (editor.draft.pages.is_empty()
                    && sources.len() == 1
                    && editor.name.read(cx).value() == editor.initial_name)
                    .then(|| format!("{} copy", sources[0].name));
                match editor.add(sources) {
                    Err(e) => s.error = Some(e.to_string()),
                    Ok(()) => {
                        if let Some(name) = name {
                            editor.name.update(cx, |field, cx| field.set(name, cx));
                        }
                    }
                }
            },
            cx,
        );
    }

    pub(super) fn add_book(&mut self, id: String, cx: &mut Cx) {
        if self.progress.is_some()
            || self.pending_output.is_some()
            || self.overlay.is_some()
            || !self.editing
            || !self.finish_crop(cx)
        {
            return;
        }
        let Some(editor) = self.editor.as_ref() else {
            return;
        };
        let session = self.session.read(cx);
        let Some(item) = session.library().and_then(|lib| lib.find(&id)) else {
            return;
        };
        let cached = editor.cached_book(&id, item.content_revision).or_else(|| {
            self.reader
                .as_ref()
                .filter(|r| r.id == id && r.content_revision == item.content_revision)
                .map(|r| r.doc.clone())
        });
        if let Some(doc) = cached {
            self.include_book(item.clone(), doc, cx);
            return;
        }
        let Some(client) = session.client.clone() else {
            return;
        };
        let room = editor.source_room(&[]).unwrap_or(0);
        let reconnecting = self.session.update(cx, |s, cx| s.reconnecting(cx));
        self.task(
            "Opening pages…",
            viewer::read_book(client, id, Some(room), reconnecting),
            |s, (_, item, book), cx| s.include_book(item, book, cx),
            cx,
        );
    }

    fn include_book(&mut self, item: Document, doc: Arc<Book>, cx: &mut Cx) {
        if let Some(error) = &doc.preview_error {
            self.error = Some(error.clone());
        } else if let Some(editor) = &mut self.editor {
            let source = Arc::new(Source {
                origin: Some((item.id, item.content_revision)),
                name: item.title,
                doc,
            });
            if let Err(error) = editor.add(vec![source]) {
                self.error = Some(error.to_string());
            }
        }
        cx.notify();
    }
}
