mod handwritten;
use super::*;

const INK_HINT: &str = "Search notebooks and PDFs…";
const INK_ROWS: usize = 5;
const INK_HEIGHT: f32 = 52.;
const VISIBLE_ROWS: usize = 8;
const LIMIT: usize = 100;
const HEIGHT: f32 = 33.;

fn result_footer(p: Palette) -> Div {
    row()
        .mt(px(4.))
        .min_h(px(24.))
        .line_height(px(16.))
        .border_t_1()
        .border_color(rgb(p.line))
        .pt(px(5.))
        .px(px(7.))
        .gap(px(12.))
}

fn search_hint() -> Div {
    row().min_h(px(20.)).px(px(7.)).gap(px(8.))
}

#[derive(Default)]
pub(in crate::workspace) struct QuickOpen {
    pub restore: Option<FocusHandle>,
    pub(in crate::workspace) ink: Option<InkSearch>,
    pending_rows: usize,
    docs: Arc<[Document]>,
    cursor: Option<usize>,
    scroll: UniformListScrollHandle,
    hits: Vec<usize>,
    query: String,
    candidates: Vec<usize>,
    too_long: bool,
}

fn available(doc: &Document) -> bool {
    !doc.trash && !doc.inherited_trash
}

fn suggestions(v: &LibraryView, recent: &[String]) -> Vec<usize> {
    let mut hits: Vec<_> = recent
        .iter()
        .filter_map(|id| {
            let index = v.docs.binary_search_by(|d| d.id.cmp(id)).ok()?;
            available(&v.docs[index]).then_some(index)
        })
        .take(VISIBLE_ROWS)
        .collect();
    for pinned in [true, false] {
        for &i in &v.index.by_name {
            if hits.len() == VISIBLE_ROWS {
                return hits;
            }
            let doc = &v.docs[i];
            if doc.pinned == pinned && available(doc) && !hits.contains(&i) {
                hits.push(i);
            }
        }
    }
    hits
}

impl QuickOpen {
    // Keep the full set of candidates in natural name order. The visible
    // results are capped, but a more specific query can surface any candidate.
    fn rank(&mut self, v: &LibraryView, input: &str, narrowed: bool) {
        let terms: Vec<_> = input.split_whitespace().take(33).collect();
        self.too_long = terms.len() > 32 || input.len() > 1024;
        self.hits.clear();
        if self.too_long {
            self.candidates.clear();
            return;
        }
        if !narrowed {
            self.candidates.clone_from(&v.index.by_name);
        }
        let mut buckets: [Vec<usize>; 4] = Default::default();
        self.candidates.retain(|&i| {
            let doc = &v.docs[i];
            if !available(doc) {
                return false;
            }
            let label = &v.index.labels[i];
            let rank = match label.find(input) {
                Some(0)
                    if doc.title.eq_ignore_ascii_case(input)
                        || (!doc.title.is_ascii() && doc.title.to_lowercase() == input) =>
                {
                    0
                }
                Some(0) => 1,
                Some(_) => 2,
                None if terms.len() > 1 && terms.iter().all(|term| label.contains(term)) => 3,
                _ => return false,
            };
            if buckets[rank].len() < LIMIT {
                buckets[rank].push(i);
            }
            true
        });
        self.hits.extend(buckets.into_iter().flatten().take(LIMIT));
    }

    pub fn search(&mut self, v: &LibraryView, input: &str, recent: &[String]) {
        let query = input.trim().to_lowercase();
        if query.is_empty() {
            self.hits = suggestions(v, recent);
            self.too_long = false;
            self.candidates.clear();
        } else {
            let narrowed = Arc::ptr_eq(&self.docs, &v.docs)
                && !self.too_long
                && !self.query.is_empty()
                && query.starts_with(&self.query);
            self.rank(v, &query, narrowed);
        }
        self.docs = v.docs.clone();
        self.query = query;
        self.cursor = (!self.hits.is_empty()).then_some(0);
        if self.cursor.is_some() {
            self.scroll.scroll_to_item(0, ScrollStrategy::Top);
        }
    }

    pub fn refresh(&mut self, v: &LibraryView, input: &str, recent: &[String]) {
        if Arc::ptr_eq(&self.docs, &v.docs) {
            return;
        }
        let selected = self.selected().map(|doc| doc.id.clone());
        self.search(v, input, recent);
        // Don't silently open a different result if sync removed the selection.
        self.cursor = selected.and_then(|id| self.hits.iter().position(|&i| v.docs[i].id == id));
        if let Some(row) = self.cursor {
            self.scroll.scroll_to_item(row, ScrollStrategy::Nearest);
        }
    }

    fn selected(&self) -> Option<&Document> {
        self.hit(self.cursor?)
    }

    fn hit(&self, row: usize) -> Option<&Document> {
        self.docs.get(*self.hits.get(row)?)
    }
}

impl Workspace {
    pub(in crate::workspace) fn can_quick_open(&self) -> bool {
        self.signed_in
            && self.overlay.is_none()
            && self.picker.is_none()
            && !self.editing
            && self.worker.is_none()
            && self.pending_output.is_none()
            && self.pending_exit.is_none()
    }

    pub(in crate::workspace) fn quick_open(&mut self, w: &mut Window, cx: &mut Cx) {
        self.open_ink_search(String::new(), w, cx);
    }

    fn open_ink_search(&mut self, query: String, w: &mut Window, cx: &mut Cx) {
        if !self.can_quick_open() {
            return;
        }
        let mut picker = QuickOpen {
            restore: w.focused(cx),
            ink: Some(InkSearch::default()),
            ..Default::default()
        };
        self.pause_page_ink();
        picker.sync_ink(&self.library, &self.session, &query, cx);
        self.value.update(cx, |field, cx| {
            field.placeholder(INK_HINT, cx);
            field.select_text(query, cx);
        });
        self.overlay = Some(Overlay::QuickOpen(Box::new(picker)));
        w.focus(&self.value.focus_handle(cx), cx);
        cx.notify();
    }

    fn open_match(&mut self, id: &str, modifiers: Modifiers, w: &mut Window, cx: &mut Cx) {
        let Some(doc) = self
            .session
            .read(cx)
            .library()
            .and_then(|lib| lib.find(id))
            .filter(|d| available(d))
        else {
            self.dismiss(w, cx);
            return;
        };
        let folder = doc.kind == "folder";
        self.dismiss(w, cx);
        if !self.can_quick_open() {
            return;
        }
        if !folder && modifiers.secondary() {
            self.open_in_window(id.to_owned(), cx);
            return;
        }
        w.focus(&self.focus, cx);
        if modifiers.shift || folder {
            if self.reader.is_some() {
                self.leave_reader(cx);
            }
            if modifiers.shift {
                self.reveal_in_parent(id.to_owned(), cx);
            } else {
                self.visit(id.to_owned(), cx);
            }
        } else if self.reader.as_ref().is_none_or(|r| r.id != id || r.quick) {
            self.open_doc(id.to_owned(), false, cx);
        }
    }

    pub(in crate::workspace) fn quick_open_key(
        &mut self,
        e: &KeyDownEvent,
        w: &mut Window,
        cx: &mut Cx,
    ) -> bool {
        let Some(Overlay::QuickOpen(picker)) = &mut self.overlay else {
            return false;
        };
        if !self.value.focus_handle(cx).is_focused(w) {
            return false;
        }
        let key = e.keystroke.key.as_str();
        let m = e.keystroke.modifiers;
        let count = picker
            .ink
            .as_ref()
            .map_or_else(|| picker.hits.len(), |ink| ink.progress.hits.len());
        if key == "enter" && !m.alt {
            if let Some(ink) = &picker.ink {
                if let Some(hit) = picker
                    .cursor
                    .and_then(|i| ink.progress.hits.get(i))
                    .cloned()
                {
                    self.open_ink_result(&hit, w, cx);
                }
            } else if let Some(doc) = picker.selected() {
                let id = doc.id.clone();
                self.open_match(&id, m, w, cx);
            }
        } else if !m.modified()
            && let Some(next) = list_target(
                key,
                picker.cursor,
                count,
                if picker.ink.is_some() {
                    INK_ROWS
                } else {
                    VISIBLE_ROWS
                },
            )
        {
            picker.cursor = Some(next);
            picker.scroll.scroll_to_item(next, ScrollStrategy::Nearest);
            cx.notify();
        } else {
            return false;
        }
        cx.stop_propagation();
        true
    }

    pub(in crate::workspace) fn quick_open_view(&self, picker: &QuickOpen, cx: &mut Cx) -> Div {
        let p = self.palette;
        let count = picker.hits.len();
        let mut scope = segmented(p);
        for (title, handwriting) in [("Handwriting", true), ("Files", false)] {
            let active = picker.ink.is_some() == handwriting;
            scope = scope.child(segment(title, title, active, p).on_click(cx.listener(
                move |s, _, w, cx| {
                    s.set_search_scope(handwriting, w, cx);
                },
            )));
        }
        let body = column().w(px(484.)).gap(px(8.)).child(
            row()
                .gap(px(8.))
                .child(div().flex_1().min_w_0().child(self.value.clone()))
                .child(scope),
        );
        if let Some(ink) = &picker.ink {
            return body.child(self.ink_results(picker, &ink.progress, cx));
        }
        if count == 0 {
            let message = if picker.too_long {
                "Try a shorter file or folder name"
            } else if picker.query.is_empty() {
                "No files or folders yet"
            } else {
                "No matching files or folders"
            };
            return body.child(search_hint().child(label(message, p)));
        }
        let list = uniform_list(
            "quick-open-list",
            count,
            cx.processor(move |s, range: std::ops::Range<usize>, _, cx| {
                let Some(Overlay::QuickOpen(picker)) = &s.overlay else {
                    return Vec::new();
                };
                range
                    .filter_map(|i| s.quick_open_row(picker, i, cx))
                    .collect()
            }),
        );
        let reveal = if cfg!(windows) {
            "Shift+Enter   Show in folder"
        } else {
            "⇧↩   Show in folder"
        };
        let other = if cfg!(windows) {
            "Ctrl+Enter   New window"
        } else {
            "⌘↩   New window"
        };
        let total = picker.candidates.len();
        let summary = match count {
            _ if picker.query.is_empty() => "Suggested".into(),
            _ if total > LIMIT => format!("First {LIMIT} of {total}"),
            1 => "1 result".into(),
            _ => format!("{count} results"),
        };
        let footer = result_footer(p)
            .child(label(summary, p))
            .child(filler())
            .when_some(picker.selected(), |r, doc| {
                r.child(label(reveal, p))
                    .when(doc.kind != "folder", |r| r.child(label(other, p)))
            });
        body.child(
            column()
                .child(
                    scroll_list("quick-results", list, &picker.scroll, p)
                        .h(px(count.min(VISIBLE_ROWS) as f32 * HEIGHT)),
                )
                .child(footer),
        )
    }

    fn quick_open_row(&self, picker: &QuickOpen, i: usize, cx: &Cx) -> Option<Stateful<Div>> {
        let p = self.palette;
        let doc = picker.hit(i)?;
        let (shape, kind) = file_row::kind(doc);
        let active = Some(i) == picker.cursor;
        let name = path(doc);
        let id = doc.id.clone();
        Some(
            row()
                .id(SharedString::from(format!("jump-{id}")))
                .role(Role::ListBoxOption)
                .aria_label(format!("{kind} {name}"))
                .aria_selected(active)
                .aria_position_in_set(i + 1)
                .aria_size_of_set(picker.hits.len())
                .h(px(HEIGHT))
                .px(px(8.))
                .pr(px(14.))
                .w_full()
                .gap(px(8.))
                .rounded(px(5.))
                .cursor_pointer()
                .when(active, |r| r.bg(rgb(p.selection)))
                .when(!active, |r| r.hover(move |r| r.bg(rgb(p.hover))))
                .child(icon(
                    shape,
                    16.,
                    if active || doc.kind == "folder" {
                        p.accent
                    } else {
                        p.muted
                    },
                ))
                .child(div().min_w_0().flex_1().truncate().child(doc.title.clone()))
                .when(!doc.folder.is_empty(), |r| {
                    r.child(
                        label(doc.folder.replace('/', " / "), p)
                            .truncate()
                            .max_w(px(178.)),
                    )
                })
                .tooltip(move |_, cx| cx.new(|_| Tip(name.clone(), p)).into())
                .on_click(cx.listener(move |s, e: &ClickEvent, w, cx| {
                    if let Some(Overlay::QuickOpen(picker)) = &s.overlay
                        && picker.hit(i).is_some_and(|doc| doc.id == id)
                    {
                        s.open_match(&id, e.modifiers(), w, cx);
                    }
                })),
        )
    }
}
