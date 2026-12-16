//! Keep the active sheet in view through edits, keyboard input and resizes.
use super::*;

impl Editor {
    fn viewport(&self) -> (f32, f32) {
        let state = self.scroll.0.borrow();
        let handle = &state.base_handle;
        (
            (-f32::from(handle.offset().y)).max(0.),
            f32::from(handle.bounds().size.height),
        )
    }

    // Keep a visible page in view when the same rows acquire a new column count.
    pub(super) fn layout_grid(&mut self, columns: usize) {
        let previous = std::mem::replace(&mut self.grid_columns, columns);
        let count = self.draft.pages.len();
        if let Some(index) = self.reveal.take() {
            let row = index.min(count) / columns;
            self.scroll.scroll_to_item(row, ScrollStrategy::Nearest);
            return;
        }
        if previous == 0 || previous == columns {
            return;
        }
        let (top, height) = self.viewport();
        let cursor = self.draft.cursor.filter(|i| {
            let center = ((*i / previous) as f32 + 0.5) * ROW;
            (top..=top + height).contains(&center)
        });
        let (index, strategy) = match cursor {
            Some(i) => (i, ScrollStrategy::Center),
            None => ((top / ROW).round() as usize * previous, ScrollStrategy::Top),
        };
        let row = index.min(count.saturating_sub(1)) / columns;
        self.scroll.scroll_to_item_strict(row, strategy);
    }
}

impl Workspace {
    pub(super) fn pick_sheet(
        &mut self,
        index: usize,
        modifiers: Modifiers,
        reveal: bool,
        cx: &mut Cx,
    ) {
        if self.progress.is_some() || self.pending_output.is_some() || !self.finish_crop(cx) {
            return;
        }
        let Some(editor) = &mut self.editor else {
            return;
        };
        if index >= editor.draft.pages.len() {
            return;
        }
        editor.invalidate_drag();
        editor.draft.pick(index, modifiers);
        if editor.panel == Panel::Crop {
            editor.load_crop(cx);
        }
        if reveal {
            editor.reveal = Some(index);
        }
        cx.notify();
    }

    pub(in crate::workspace) fn editor_key(
        &mut self,
        event: &KeyDownEvent,
        w: &mut Window,
        cx: &mut Cx,
    ) {
        if self.progress.is_some() || self.pending_output.is_some() {
            return;
        }
        let Some(editor) = &mut self.editor else {
            return;
        };
        let key = event.keystroke.key.as_str();
        if !self.focus.is_focused(w) {
            if editor.panel == Panel::Library
                && editor.library.search.focus_handle(cx).is_focused(w)
            {
                self.source_key(key, w, cx);
                return;
            }
            if key == "enter" {
                let action = if editor.target.focus_handle(cx).is_focused(w) {
                    Some(Edit::Move)
                } else if editor
                    .margins
                    .iter()
                    .any(|field| field.focus_handle(cx).is_focused(w))
                {
                    if editor.crop_input.is_err() {
                        return;
                    }
                    // Enter only commits changes. Mixed selections require an
                    // explicit click to apply the first page's current values.
                    editor.pending_crop().then_some(Edit::ApplyCrop)
                } else if editor.name.focus_handle(cx).is_focused(w) {
                    None
                } else {
                    return;
                };
                if let Some(action) = action {
                    self.edit(action, cx);
                    if self.error.is_some() {
                        return;
                    }
                }
                w.focus(&self.focus, cx);
            }
            return;
        }
        if editor.draft.pages.is_empty() {
            return;
        }
        if matches!(key, "backspace" | "delete") {
            if !event.is_held && !event.keystroke.modifiers.modified() {
                self.edit(Edit::Remove, cx);
            }
            return;
        }
        let (top, height) = editor.viewport();
        let columns = columns(w);
        let count = editor.draft.pages.len();
        let modifiers = event.keystroke.modifiers;
        let cursor = editor.draft.cursor.unwrap_or_default();
        let visible = if editor.reveal.is_some() || modifiers.shift {
            cursor
        } else {
            visible_grid_cursor(cursor, count, columns, ROW, top, height)
        };
        let Some(next) = grid_target(key, visible, count, columns, (height / ROW) as usize) else {
            return;
        };
        let target = if editor.draft.cursor.is_none() && !matches!(key, "home" | "end") {
            visible
        } else {
            next
        };
        // Select All puts the cursor on page one. Home must still narrow
        // the selection before Delete, even when the cursor doesn't move.
        let selected = &editor.draft.selected;
        let collapse = !modifiers.shift
            && !modifiers.secondary()
            && (selected.len() != 1 || !selected.contains(&target));
        if editor.draft.cursor != Some(target) || collapse {
            self.pick_sheet(target, modifiers, true, cx);
        } else if matches!(key, "home" | "end") {
            // A wheel scroll can hide the cursor. Reveal it without
            // committing a pending crop or toggling an existing selection.
            editor.reveal = Some(target);
            cx.notify();
        }
    }
}
