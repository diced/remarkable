//! Virtual sheet grid and drag reordering.
mod navigation;
use super::*;
use std::collections::BTreeSet;

const CELL: f32 = 144.;
const ROW: f32 = 196.;

fn columns(w: &Window) -> usize {
    (((f32::from(w.viewport_size().width) - panel::SIDEBAR - 16.) / CELL).floor() as usize).max(1)
}

#[derive(Clone, Copy)]
struct PageDrag {
    owner: EntityId,
    revision: u64,
    index: usize,
    count: usize,
    palette: Palette,
}

impl Render for PageDrag {
    fn render(&mut self, _: &mut Window, _: &mut Context<Self>) -> impl IntoElement {
        row()
            .bg(rgb(self.palette.accent))
            .text_color(rgb(self.palette.on_accent))
            .rounded(px(6.))
            .px(px(9.))
            .py(px(5.))
            .text_size(px(12.))
            .child(if self.count == 1 {
                format!("Page {}", self.index + 1)
            } else {
                format!("{} pages", self.count)
            })
    }
}

impl Workspace {
    fn drop_page(&mut self, drag: &PageDrag, target: usize, cx: &mut Cx) {
        let Some(editor) = self.editor.as_mut() else {
            return;
        };
        // Selection, undo or a document change can make the dragged indices stale.
        if drag.owner != editor.name.entity_id()
            || drag.revision != editor.drag_revision
            || self.progress.is_some()
            || self.pending_output.is_some()
        {
            return;
        }
        // Committing a pending crop resets the hover marker.
        let after = editor.after_tile.take();
        let target = target + usize::from(after == Some(target));
        if !self.finish_crop(cx) {
            return;
        }
        let Some(editor) = &mut self.editor else {
            return;
        };
        let draft = &editor.draft;
        if drag.index >= draft.pages.len() || target > draft.pages.len() {
            return;
        }
        let single;
        let selection = if draft.selected.contains(&drag.index) {
            &draft.selected
        } else {
            single = BTreeSet::from([drag.index]);
            &single
        };
        let position = target - selection.range(..target).count();
        if selection
            .iter()
            .copied()
            .eq(position..position + selection.len())
        {
            return;
        }
        if let Ok(next) = draft.with_moved(selection, position) {
            editor.replace(next);
            cx.notify();
        }
    }

    fn preview_sheet(&mut self, sheet: &Sheet, window: &mut Window, cx: &mut Cx) -> Div {
        let source = &sheet.source.doc.pages[sheet.page];
        let [l, t, r, b] = sheet.crop().map(|v| v as f32 / 100.);
        let (w, h) = (source.width as f32, source.height as f32);
        let fit = (116. / w).min(144. / h);
        let scale = (116. / (w * (1. - l - r)))
            .min(144. / (h * (1. - t - b)))
            .min(fit * 2.);
        let (width, height) = (w * scale, h * scale);
        let preview = if let Some(paper) = sheet.paper {
            let mut paper_preview = column().w(px(width)).h(px(height)).bg(rgb(0xffffff));
            if paper == Paper::Lined {
                paper_preview = paper_preview.child(
                    canvas(
                        |_, _, _| (),
                        move |bounds, _, w, _| {
                            let step = (18. * scale).max(1.);
                            let mut y = bounds.top() + px(36. * scale);
                            while y < bounds.bottom() - px(12. * scale) {
                                let line = Bounds::new(
                                    point(bounds.left() + px(12. * scale), y),
                                    size(
                                        (bounds.size.width - px(24. * scale)).max(px(0.)),
                                        px(0.5),
                                    ),
                                );
                                w.paint_quad(fill(line, rgb(0xd4d4d4)));
                                y += px(step);
                            }
                        },
                    )
                    .size_full(),
                );
            }
            paper_preview
        } else {
            self.preview(
                sheet.source.doc.clone(),
                sheet.page,
                width,
                height,
                window,
                cx,
            )
        };
        div()
            .relative()
            .w(px(width * (1. - l - r)))
            .h(px(height * (1. - t - b)))
            .overflow_hidden()
            .shadow_sm()
            .child(preview.absolute().left(px(-l * width)).top(px(-t * height)))
    }

    fn sheet_cell(&mut self, index: usize, window: &mut Window, cx: &mut Cx) -> Stateful<Div> {
        let p = self.palette;
        let editor = self.editor.as_ref().unwrap();
        let after = editor.after_tile == Some(index);
        let cell = column()
            .id(("sheet", index))
            .flex_shrink_0()
            .w(px(CELL))
            .h(px(ROW))
            .justify_center()
            .items_center()
            .gap(px(4.))
            .border_x_2()
            .border_color(transparent_black())
            .on_drag_move(
                cx.listener(move |s, event: &DragMoveEvent<PageDrag>, _, cx| {
                    if event.bounds.contains(&event.event.position)
                        && let Some(editor) = &mut s.editor
                    {
                        let after = (event.event.position.x > event.bounds.center().x
                            && index < editor.draft.pages.len())
                        .then_some(index);
                        if editor.after_tile != after {
                            editor.after_tile = after;
                            cx.notify();
                        }
                    }
                }),
            )
            .drag_over::<PageDrag>(move |style, _, _, _| {
                let style = style.border_color(rgb(p.accent)).bg(rgb(p.hover));
                if after {
                    style.border_l_0()
                } else {
                    style.border_r_0()
                }
            })
            .on_drop(cx.listener(move |s, drag: &PageDrag, _, cx| s.drop_page(drag, index, cx)));
        let Some(mut sheet) = editor.draft.pages.get(index).cloned() else {
            return cell
                .role(Role::Button)
                .aria_label("Add PDFs")
                .when(
                    self.progress.is_none() && self.pending_output.is_none(),
                    |tile| {
                        tile.cursor_pointer()
                            .hover(move |s| s.bg(rgb(p.hover)))
                            .on_click(cx.listener(|s, _, w, cx| s.pick_pdfs(w, cx)))
                    },
                )
                .child(icon("Plus", 19., p.accent))
                .child(label("Add PDFs…", p));
        };
        let selected = editor.draft.selected.contains(&index);
        let cursor = editor.draft.cursor == Some(index) && self.focus.is_focused(window);
        if selected
            && editor.panel == Panel::Crop
            && let Ok(crop) = editor.crop_input
            && crop != editor.initial_margins
        {
            sheet.margins = crop;
        }
        let drag = PageDrag {
            owner: editor.name.entity_id(),
            revision: editor.drag_revision,
            index,
            palette: p,
            count: if selected {
                editor.draft.selected.len()
            } else {
                1
            },
        };
        let caption = sheet.label(index);
        let description = format!("Page {} · {caption}", index + 1);
        cell.cursor_pointer()
            .role(Role::ListBoxOption)
            .aria_position_in_set(index + 1)
            .aria_size_of_set(editor.draft.pages.len())
            .aria_selected(selected)
            .aria_label(description.clone())
            .when(caption.len() > 12, |cell| {
                cell.tooltip(move |_, cx| cx.new(|_| Tip(description.clone(), p)).into())
            })
            .when(selected, |tile| tile.bg(rgb(p.selection)))
            .when(!selected, |tile| tile.hover(move |s| s.bg(rgb(p.hover))))
            .on_drag(drag, |value, _, _, cx| cx.new(|_| *value))
            .on_click(cx.listener(move |s, event: &ClickEvent, w, cx| {
                w.focus(&s.focus, cx);
                s.pick_sheet(index, event.modifiers(), false, cx);
            }))
            .child(
                row()
                    .h(px(144.))
                    .justify_center()
                    .child(self.preview_sheet(&sheet, window, cx)),
            )
            .child(
                row()
                    .w_full()
                    .px(px(9.))
                    .gap(px(5.))
                    .text_size(px(12.))
                    .child(
                        div()
                            .font_weight(FontWeight::SEMIBOLD)
                            .flex_shrink_0()
                            .when(cursor, |n| n.text_color(rgb(p.accent)).underline())
                            .child((index + 1).to_string()),
                    )
                    .child(label(caption, p).truncate().min_w_0().flex_1())
                    .when(sheet.paper.is_none(), |bar| {
                        bar.when_some(
                            self.previews.warning(&sheet.source.doc, sheet.page),
                            |s, message| s.child(page_warning(message, p)),
                        )
                    })
                    .when(selected, |s| s.child(icon("Check", 12., p.accent))),
            )
    }

    pub(super) fn sheet_grid(&mut self, w: &mut Window, cx: &mut Cx) -> AnyElement {
        let p = self.palette;
        let editor = self.editor.as_mut().unwrap();
        let count = editor.draft.pages.len();
        let cols = columns(w);
        self.previews
            .fit_grid(cols, f32::from(w.viewport_size().height) / ROW, count);
        if !cx.has_active_drag() {
            editor.after_tile = None;
        }
        editor.layout_grid(cols);
        let scroll = editor.scroll.clone();
        let grid = preview_list(
            "sheets",
            (count + 1).div_ceil(cols),
            ROW,
            cx,
            move |s, i, w, cx| {
                row()
                    .size_full()
                    .justify_center()
                    .children((i * cols..(i + 1) * cols).map(|index| {
                        if index > count {
                            div().w(px(CELL)).into_any_element()
                        } else {
                            s.sheet_cell(index, w, cx).into_any_element()
                        }
                    }))
            },
        );
        scroll_list("editor-scroll", grid, &scroll, p)
            .flex_1()
            .h_full()
            .bg(rgb(p.canvas))
            .into_any_element()
    }
}
