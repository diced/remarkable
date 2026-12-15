use super::*;

const GAP: f32 = 12.;
const CAPTION: f32 = 28.;
const TARGET_WIDTH: [f32; 5] = [156., 222., 304., 448., 720.];
pub(super) const DEFAULT_SCALE: usize = 1;

/// Rows are uniform even for a mix of portrait, landscape and continuous pages.
#[derive(Clone, Copy, PartialEq)]
pub(super) struct Grid {
    columns: usize,
    width: f32,
    height: f32,
    row_height: f32,
    viewport: f32,
}
impl Grid {
    fn new(w: &Window, count: usize, scale: usize) -> Self {
        let space = f32::from(w.viewport_size().width) - GAP;
        let viewport = f32::from(w.viewport_size().height) - super::controls::CHROME - GAP;
        let target = TARGET_WIDTH[scale];
        let columns = ((space / target).floor() as usize).clamp(1, count);
        let max_width = if count <= 3 {
            (target * 1.7).min(720.)
        } else {
            target * 1.25
        };
        let width = (space / columns as f32 - GAP).min(max_width).floor();
        let height = (width * 1.27)
            .min(viewport - GAP - CAPTION - 4.)
            .max(80.)
            .floor();
        let row_height = height + CAPTION + 4. + GAP;
        Self {
            columns,
            width,
            height,
            row_height,
            viewport,
        }
    }
}

impl Picker {
    pub(super) fn can_enlarge(&self) -> bool {
        self.scale + 1 < TARGET_WIDTH.len()
    }
    fn visible_count(&self) -> usize {
        self.review
            .as_ref()
            .map_or(self.doc.pages.len(), |v| v.len())
    }
    fn at(&self, position: usize) -> usize {
        self.review.as_ref().map_or(position, |v| v[position])
    }
    fn position(&self) -> usize {
        self.review.as_ref().map_or(self.cursor, |v| {
            v.partition_point(|&n| n < self.cursor).min(v.len() - 1)
        })
    }
    fn scroll_y(&self) -> f32 {
        (-f32::from(self.scroll.0.borrow().base_handle.offset().y)).max(0.)
    }
    fn visible_position(&self, grid: Grid) -> usize {
        let cursor = self.position();
        if self.reveal {
            return cursor;
        }
        // Keep the cursor on the same page while its row's center is in view.
        // A scroll to the bottom often leaves a fractional row at the top.
        let y = self.scroll_y();
        let first = (y / grid.row_height - 0.5).ceil() as usize;
        let last = ((y + grid.viewport) / grid.row_height - 0.5).floor() as usize;
        let visible = (cursor / grid.columns).clamp(first, last.max(first));
        (visible * grid.columns + cursor % grid.columns).min(self.visible_count() - 1)
    }
    pub(in crate::workspace) fn zoom(&mut self, factor: f32) {
        if self.whole() {
            return;
        }
        let next = if factor <= 0. {
            DEFAULT_SCALE
        } else if factor > 1. {
            (self.scale + 1).min(TARGET_WIDTH.len() - 1)
        } else {
            self.scale.saturating_sub(1)
        };
        if next == self.scale {
            return;
        }
        self.cursor = self.keyboard_page();
        self.scale = next;
        self.reveal = true;
    }
    pub(super) fn move_cursor(&mut self, key: &str) -> bool {
        let Some(grid) = self.grid else { return false };
        let Some(next) = grid_target(
            key,
            self.visible_position(grid),
            self.visible_count(),
            grid.columns,
            (grid.viewport / grid.row_height) as usize,
        ) else {
            return false;
        };
        self.cursor = self.at(next);
        self.keyboard = true;
        self.reveal = true;
        true
    }
    pub(super) fn keyboard_page(&self) -> usize {
        self.grid
            .map_or(self.cursor, |g| self.at(self.visible_position(g)))
    }
    pub(super) fn focus_grid(&mut self) {
        if !self.whole() {
            self.cursor = self.keyboard_page();
            self.keyboard = true;
            self.reveal = true;
        }
    }
    fn layout(&mut self, w: &Window) -> Grid {
        let next = Grid::new(w, self.visible_count(), self.scale);
        if self.reveal {
            self.reveal = false;
            let row = self.position() / next.columns;
            if self.grid.is_none() {
                self.scroll
                    .scroll_to_item_strict(row, ScrollStrategy::Center);
            } else {
                self.scroll.scroll_to_item(row, ScrollStrategy::Nearest);
            }
        } else if let Some(previous) = self.grid
            && previous != next
        {
            let position = self.visible_position(previous);
            self.cursor = self.at(position);
            self.scroll
                .scroll_to_item_strict(position / next.columns, ScrollStrategy::Center);
        }
        self.grid = Some(next);
        next
    }
}

impl Workspace {
    fn export_tile(
        &mut self,
        pos: usize,
        focused_page: Option<usize>,
        grid: Grid,
        w: &mut Window,
        cx: &mut Cx,
    ) -> Stateful<Div> {
        let p = self.palette;
        let picker = self.picker.as_ref().unwrap();
        let index = picker.at(pos);
        let selected = picker.selection.as_ref().is_ok_and(|s| s.contains(index));
        let active = focused_page == Some(index);
        let current = index == picker.current;
        let doc = picker.doc.clone();
        let page = &doc.pages[index];
        let annotated = page.annotated;
        let aspect = (page.width / page.height) as f32;
        let width = (grid.width - 4.).min(grid.height * aspect);
        let warning = self.previews.warning(&doc, index);
        let preview = self.preview(doc, index, width, width / aspect, w, cx);
        let number = format!("Page {}", index + 1);
        let edge = if active {
            p.text
        } else if selected {
            p.accent
        } else {
            p.line
        };
        column()
            .id(("export-page", index))
            .role(Role::Button)
            .aria_label(number.clone())
            .aria_selected(selected)
            .flex_shrink_0()
            .w(px(grid.width))
            .h(px(grid.row_height - GAP))
            .cursor_pointer()
            .overflow_hidden()
            .rounded(px(5.))
            .border_2()
            .border_color(rgb(edge))
            .when(!selected && !active, |s| {
                s.hover(move |s| s.border_color(rgb(p.muted)))
            })
            .child(
                row()
                    .w_full()
                    .h(px(grid.height))
                    .bg(rgb(0xffffff))
                    .justify_center()
                    .child(preview),
            )
            .child(
                row()
                    .w_full()
                    .h(px(CAPTION))
                    .gap(px(6.))
                    .px(px(8.))
                    .border_t_1()
                    .border_color(rgb(if selected { p.accent } else { p.line }))
                    .bg(rgb(if selected { p.selection } else { p.bg }))
                    .text_size(px(12.))
                    .child(div().font_weight(FontWeight::MEDIUM).child(number))
                    .when(current && grid.width >= 173. && warning.is_none(), |s| {
                        s.child(label("Current", p))
                    })
                    .child(filler())
                    .when(annotated && warning.is_none(), |s| {
                        s.child(icon("NotebookMark", 13., p.muted))
                    })
                    .when_some(warning, |s, message| s.child(page_warning(message, p)))
                    .child(check_mark(selected, p)),
            )
            .on_click(cx.listener(move |s, event: &ClickEvent, w, cx| {
                if let Some(picker) = &mut s.picker {
                    picker.choose(index, event.modifiers().shift, false, cx);
                    w.focus(&s.focus, cx);
                    cx.notify()
                }
            }))
    }

    pub(super) fn page_grid(&mut self, w: &mut Window, cx: &mut Cx) -> Div {
        let p = self.palette;
        let picker = self.picker.as_mut().unwrap();
        let count = picker.visible_count();
        let grid = picker.layout(w);
        self.previews
            .fit_grid(grid.columns, grid.viewport / grid.row_height, count);
        let rows = count.div_ceil(grid.columns);
        let strip_width = (grid.width + GAP) * grid.columns as f32 - GAP;
        let list = preview_list(
            "export-grid",
            rows,
            grid.row_height,
            cx,
            move |s, row_index, w, cx| {
                // Resolve focus after the list has applied any pending scroll request.
                let focused_page = s
                    .picker
                    .as_ref()
                    .filter(|picker| picker.keyboard && s.focus.is_focused(w))
                    .map(Picker::keyboard_page);
                let start = row_index * grid.columns;
                let items = (start..(start + grid.columns).min(count))
                    .map(|pos| s.export_tile(pos, focused_page, grid, w, cx));
                row()
                    .size_full()
                    .justify_center()
                    .child(row().w(px(strip_width)).gap(px(GAP)).children(items))
            },
        );
        scroll_list("export-scroll", list, &picker.scroll, p)
            .flex_1()
            .w_full()
            .bg(rgb(p.canvas))
            .py(px(GAP / 2.))
    }
}
