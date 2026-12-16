//! Choose a document to append without disturbing the file browser's query.
use super::*;
use crate::session::Index;
use std::sync::Weak;

const VISIBLE_ROWS: usize = 5;

pub(super) struct SourceList {
    pub(super) search: Field,
    _edits: Subscription,
    index: Weak<Index>,
    rows: Arc<[usize]>,
    cursor: Option<usize>,
    scroll: UniformListScrollHandle,
}

impl SourceList {
    pub(super) fn new(appearance: Appearance, cx: &mut Cx) -> Self {
        let search = cx.new(|cx| TextInput::new("Find a document", false, appearance, cx));
        let edits = cx.subscribe(&search, |s, _, _: &field::Edited, cx| {
            if let Some(editor) = &mut s.editor {
                let list = &mut editor.library;
                list.index = Weak::new();
                list.refresh(&s.library.index, cx);
                // A refresh must not choose a different document for Enter.
                if list.rows.len() == 1 && !list.search.read(cx).value().trim().is_empty() {
                    list.cursor = Some(0);
                }
                cx.notify();
            }
        });
        Self {
            search,
            _edits: edits,
            index: Weak::new(),
            rows: Arc::default(),
            cursor: None,
            scroll: UniformListScrollHandle::new(),
        }
    }

    // Reuse the catalog's name order and normalized title and folder labels.
    // Page thumbnails can finish in any order without refiltering this list.
    pub(super) fn refresh(&mut self, index: &Arc<Index>, cx: &App) {
        if self.index.as_ptr() == Arc::as_ptr(index) {
            return;
        }
        self.index = Arc::downgrade(index);
        let query = search_text(self.search.read(cx).value().trim());
        self.rows = if query.is_empty() {
            index.documents.clone()
        } else {
            let matches = crate::workspace::library::word_filter(&query);
            index
                .documents
                .iter()
                .copied()
                .filter(|&i| matches(&index.labels[i].text))
                .collect()
        };
        self.cursor = None;
        self.scroll = UniformListScrollHandle::new();
    }
}

impl Workspace {
    pub(in crate::workspace) fn find_source(&mut self, w: &mut Window, cx: &mut Cx) {
        if self.progress.is_some() || self.pending_output.is_some() {
            return;
        }
        self.edit(Edit::Panel(Panel::Library), cx);
        if let Some(editor) = &mut self.editor
            && editor.panel == Panel::Library
        {
            editor.library.cursor = None;
            let search = &editor.library.search;
            w.focus(&search.focus_handle(cx), cx);
            search.update(cx, |field, cx| field.select_all(w, cx));
        }
    }

    pub(super) fn source_key(&mut self, key: &str, w: &mut Window, cx: &mut Cx) {
        let Some(editor) = &mut self.editor else {
            return;
        };
        let list = &mut editor.library;
        list.refresh(&self.library.index, cx);
        if key == "enter" {
            if let Some(row) = list.cursor {
                let id = self.library.docs[list.rows[row]].id.clone();
                w.focus(&self.focus, cx);
                self.add_book(id, cx);
            }
            return;
        }
        let Some(next) = list_target(key, list.cursor, list.rows.len(), VISIBLE_ROWS) else {
            return;
        };
        list.cursor = Some(next);
        list.scroll.scroll_to_item(next, ScrollStrategy::Nearest);
        cx.notify();
    }

    pub(super) fn source_list(&self, editor: &Editor, cx: &mut Cx) -> Div {
        let p = self.palette;
        let sources = &editor.library;
        let panel = column()
            .gap(px(5.))
            .child(label("Append a document", p))
            .child(sources.search.clone());
        if sources.rows.is_empty() {
            return panel.child(label("No matching documents", p));
        }
        let docs = self.library.docs.clone();
        let rows = sources.rows.clone();
        let cursor = sources.cursor;
        let height = 42. * rows.len().min(VISIBLE_ROWS) as f32;
        let list = uniform_list(
            "pdf-library",
            rows.len(),
            cx.processor(move |_, range: std::ops::Range<usize>, _, cx| {
                range
                    .map(|i| {
                        let doc = &docs[rows[i]];
                        let id = SharedString::from(doc.id.clone());
                        let path = crate::session::path(doc);
                        let folder = if doc.folder.is_empty() {
                            "My files".into()
                        } else {
                            doc.folder.clone()
                        };
                        column()
                            .id(id.clone())
                            .w_full()
                            .role(Role::Button)
                            .aria_label(format!("Append {path}"))
                            .aria_selected(cursor == Some(i))
                            .tooltip(move |_, cx| cx.new(|_| Tip(path.clone(), p)).into())
                            .h(px(42.))
                            .justify_center()
                            .cursor_pointer()
                            .rounded(px(4.))
                            .pl(px(5.))
                            .pr(px(11.))
                            .when(cursor == Some(i), |s| s.bg(rgb(p.selection)))
                            .hover(move |s| s.bg(rgb(p.hover)))
                            .child(div().truncate().child(doc.title.clone()))
                            .child(label(folder, p).truncate())
                            .on_click(cx.listener(move |s, _, w, cx| {
                                w.focus(&s.focus, cx);
                                s.add_book(id.to_string(), cx)
                            }))
                    })
                    .collect::<Vec<_>>()
            }),
        );
        panel.child(
            scroll_list("source-scroll", list, &sources.scroll, p)
                .h(px(height))
                .w_full(),
        )
    }
}
