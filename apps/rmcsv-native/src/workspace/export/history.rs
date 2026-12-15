//! Grid actions own their history. A focused Range field uses its own text undo.
use super::*;
use std::collections::VecDeque;

const LIMIT: usize = 32;

#[derive(Default)]
pub(super) struct History {
    undo: VecDeque<Step>,
    redo: Vec<Step>,
    typing: bool,
}

struct Step {
    selection: Selection,
    preset: Preset,
    before: bool,
    after: bool,
    cursor: usize,
    anchor: usize,
    review: bool,
    warning: Option<String>,
}

impl Picker {
    fn step(&self) -> Option<Step> {
        Some(Step {
            selection: self.selection.as_ref().ok()?.clone(),
            preset: self.preset,
            before: self.before,
            after: self.after,
            cursor: self.cursor,
            anchor: self.anchor,
            review: self.review.is_some(),
            warning: self.search_warning.clone(),
        })
    }

    pub(super) fn checkpoint(&mut self, typing: bool) {
        // Keep a single grid undo for a run of typing, including half-written ranges.
        if std::mem::replace(&mut self.history.typing, typing) && typing {
            return;
        }
        self.history.redo.clear();
        let Some(step) = self.step() else { return };
        if self.history.undo.len() == LIMIT {
            self.history.undo.pop_front();
        }
        self.history.undo.push_back(step);
    }

    pub(super) fn can_restore(&self, redo: bool) -> bool {
        !self.whole()
            && self.menu.is_none()
            && if redo {
                !self.history.redo.is_empty()
            } else {
                !self.history.undo.is_empty()
            }
    }

    fn restore(&mut self, redo: bool, cx: &mut Cx) {
        let step = if redo {
            self.history.redo.pop()
        } else {
            self.history.undo.pop_back()
        };
        let Some(step) = step else { return };
        if let Some(now) = self.step() {
            if redo {
                self.history.undo.push_back(now);
            } else {
                self.history.redo.push(now);
            }
        }
        self.history.typing = false;
        self.extension = None;
        self.preset = step.preset;
        self.before = step.before;
        self.after = step.after;
        self.cursor = step.cursor;
        self.anchor = step.anchor;
        self.search_warning = step.warning;
        self.review = step.review.then(|| step.selection.indices().into());
        self.reveal = true;
        self.keyboard = true;
        self.sync_range(step.selection, cx);
    }
}

impl Workspace {
    pub(in crate::workspace) fn restore_selection(
        &mut self,
        redo: bool,
        w: &mut Window,
        cx: &mut Cx,
    ) {
        if self.editing
            || self.overlay.is_some()
            || self.progress.is_some()
            || self.pending_output.is_some()
        {
            return;
        }
        if let Some(picker) = &mut self.picker
            && picker.can_restore(redo)
        {
            picker.restore(redo, cx);
            w.focus(&self.focus, cx);
            cx.notify();
        }
    }
}
