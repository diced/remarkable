use super::*;
use crate::session::{BookmarksChanged, Preferences};

const THUMBNAIL_HEIGHT: f32 = 143.;

#[derive(Clone, Copy, Default, PartialEq)]
enum Filter {
    #[default]
    All,
    Bookmarks,
    Annotated,
}

#[derive(Default)]
pub(super) struct Thumbnails {
    filter: Filter,
    indices: Vec<usize>,
    scroll: UniformListScrollHandle,
}

impl Thumbnails {
    fn count(&self, total: usize) -> usize {
        if self.filter == Filter::All {
            total
        } else {
            self.indices.len()
        }
    }

    fn page(&self, row: usize) -> usize {
        if self.filter == Filter::All {
            row
        } else {
            self.indices[row]
        }
    }

    pub(super) fn reveal(&self, page: usize, strategy: ScrollStrategy) {
        let row = if self.filter == Filter::All {
            page
        } else {
            let Ok(row) = self.indices.binary_search(&page) else {
                return;
            };
            row
        };
        self.scroll.scroll_to_item(row, strategy);
    }
}

impl Reader {
    fn filter_pages(&mut self, filter: Filter, prefs: &Preferences) {
        let changed = self.thumbs.filter != filter;
        self.thumbs.filter = filter;
        self.thumbs.indices.clear();
        let indices = &mut self.thumbs.indices;
        match filter {
            Filter::All => {}
            Filter::Bookmarks => indices.extend(prefs.bookmarked_pages(&self.id, &self.doc.pages)),
            Filter::Annotated => indices.extend(
                self.doc
                    .pages
                    .iter()
                    .enumerate()
                    .filter_map(|(i, page)| page.annotated.then_some(i)),
            ),
        }
        // In-place bookmark edits leave the rail where the reader was looking.
        if changed {
            self.thumbs.scroll = UniformListScrollHandle::new();
            self.thumbs.reveal(self.page, ScrollStrategy::Center);
        }
    }

    pub(super) fn restore_filter(&mut self, old: &Self, prefs: &Preferences) {
        if old.thumbs.filter != Filter::All {
            self.filter_pages(old.thumbs.filter, prefs);
        }
    }
}

impl Workspace {
    pub(in crate::workspace) fn bookmarks_changed(
        &mut self,
        session: Entity<Session>,
        change: &BookmarksChanged,
        cx: &mut Cx,
    ) {
        let Some(r) = self.reader.as_mut().filter(|r| r.id == change.0) else {
            return;
        };
        if r.thumbs.filter == Filter::Bookmarks {
            r.filter_pages(Filter::Bookmarks, &session.read(cx).prefs);
        }
        cx.notify();
    }

    pub(in crate::workspace) fn bookmark_page(&mut self, cx: &mut Cx) {
        if let Some(r) = &self.reader
            && let Some(page) = r.doc.pages.get(r.page)
        {
            self.session
                .update(cx, |s, cx| s.toggle_bookmark(&r.id, &page.id, cx));
        }
    }

    pub(super) fn bookmarks_button(&self, r: &Reader, cx: &Cx) -> Stateful<Div> {
        let active = self
            .session
            .read(cx)
            .prefs
            .bookmarked(&r.id, &r.doc.pages[r.page].id);
        let name = if active {
            "Remove bookmark"
        } else if self.session.read(cx).remember {
            "Bookmark page"
        } else {
            "Bookmark for this session"
        };
        let icon = if active { "Bookmarked" } else { "Bookmark" };
        let shortcut = if cfg!(windows) { "Ctrl+D" } else { "⌘D" };
        let p = self.palette;
        let button = glyph("bookmark", icon, format!("{name}  {shortcut}"), p)
            .aria_toggled(active.into())
            .when(active, |b| b.bg(rgb(p.selection)));
        self.toolbar_button(button, true, cx, |s, _, cx| s.bookmark_page(cx))
    }

    pub(super) fn thumbnails(&self, r: &Reader, cx: &mut Cx) -> Div {
        let p = self.palette;
        let count = r.thumbs.count(r.doc.pages.len());
        let options = [
            (Filter::All, "Sheets", "All pages"),
            (Filter::Bookmarks, "Bookmark", "Bookmarked pages"),
            (Filter::Annotated, "Pen", "Annotated pages"),
        ];
        let filters = row()
            .justify_center()
            .gap(px(6.))
            .h(px(36.))
            .flex_shrink_0()
            .children(options.map(|(filter, image, title)| {
                let active = filter == r.thumbs.filter;
                let option = glyph(title, image, title, p)
                    .aria_toggled(active.into())
                    .when(active, |s| s.bg(rgb(p.selection)));
                self.toolbar_button(option, true, cx, move |s, _, cx| {
                    if let Some(reader) = &mut s.reader
                        && reader.thumbs.filter != filter
                    {
                        reader.filter_pages(filter, &s.session.read(cx).prefs);
                        cx.notify();
                    }
                })
            }));
        let mut rail = column()
            .w(px(THUMBNAIL_RAIL))
            .h_full()
            .flex_shrink_0()
            .bg(rgb(p.panel))
            .border_r_1()
            .border_color(rgb(p.line))
            .child(filters);
        if count == 0 {
            let message = if r.thumbs.filter == Filter::Bookmarks {
                if cfg!(windows) {
                    "Ctrl+D to bookmark a page"
                } else {
                    "⌘D to bookmark a page"
                }
            } else {
                "No annotations"
            };
            rail = rail.child(label(message, p).p(px(10.)).text_center());
        } else {
            let list = preview_list("thumbnails", count, THUMBNAIL_HEIGHT, cx, Self::thumbnail);
            rail = rail.child(scroll_list("thumbnail-scroll", list, &r.thumbs.scroll, p).flex_1());
        }
        rail
    }
    fn thumbnail(&mut self, row_ix: usize, w: &mut Window, cx: &mut Cx) -> Stateful<Div> {
        let r = self.reader.as_ref().unwrap();
        let p = self.palette;
        let index = r.thumbs.page(row_ix);
        let selected = r.page == index;
        let doc = r.doc.clone();
        let page = &doc.pages[index];
        let marked = self.session.read(cx).prefs.bookmarked(&r.id, &page.id);
        let width = 91f32.min(112. * (page.width / page.height) as f32).max(1.);
        let height = (width * (page.height / page.width) as f32).min(112.);
        column()
            .id(("thumb", index))
            .role(Role::Button)
            .aria_label(format!(
                "Page {}{}",
                index + 1,
                if marked { ", bookmarked" } else { "" }
            ))
            .aria_selected(selected)
            .w_full()
            .h_full()
            .gap(px(4.))
            .items_center()
            .justify_center()
            .cursor_pointer()
            .when(!selected, |s| s.hover(move |s| s.bg(rgb(p.hover))))
            .child(
                div()
                    .border_2()
                    .border_color(rgb(if selected { p.accent } else { p.line }))
                    .child(self.preview(doc, index, width, height, w, cx)),
            )
            .child(
                row()
                    .gap(px(3.))
                    .when(marked, |s| s.child(icon("Bookmarked", 12., p.accent)))
                    .child(label((index + 1).to_string(), p).when(selected, |n| {
                        n.font_weight(FontWeight::SEMIBOLD)
                            .text_color(rgb(p.accent))
                    })),
            )
            .on_click(cx.listener(move |s, _, w, cx| {
                w.focus(&s.focus, cx);
                s.jump(index, cx)
            }))
    }
}
