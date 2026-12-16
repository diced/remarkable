//! Keep explicit jumps separate from ordinary scrolling and page turns.
use super::*;
use std::collections::VecDeque;

const LIMIT: usize = 100;

#[derive(Default)]
pub(super) struct History {
    back: VecDeque<Location>,
    forward: VecDeque<Location>,
}

#[derive(Clone, Copy)]
struct Location {
    page: usize,
    offset: [f32; 2],
}

impl Reader {
    fn location(&self) -> Location {
        Location {
            page: self.page,
            offset: self.page_offset(),
        }
    }

    fn visit(&mut self, target: Location) {
        self.set_page(target.page);
        self.restore_offset(target.offset);
    }

    fn destination(&self, forward: bool) -> Option<usize> {
        let history = &self.history;
        let stack = if forward {
            &history.forward
        } else {
            &history.back
        };
        stack.back().map(|loc| loc.page)
    }

    pub(super) fn remember_jump(&mut self) {
        let location = self.location();
        self.history.forward.clear();
        if self.history.back.len() == LIMIT {
            self.history.back.pop_front();
        }
        self.history.back.push_back(location);
    }

    fn revisit(&mut self, forward: bool) -> bool {
        if self.page >= self.doc.pages.len() {
            return false;
        }
        let current = self.location();
        let History {
            back,
            forward: next,
        } = &mut self.history;
        let (from, to) = if forward { (next, back) } else { (back, next) };
        let Some(target) = from
            .pop_back()
            .filter(|loc| loc.page < self.doc.pages.len())
        else {
            return false;
        };
        to.push_back(current);
        self.visit(target);
        true
    }
}

impl Workspace {
    pub(in crate::workspace) fn can_go_forward(&self) -> bool {
        self.overlay.is_none()
            && !self.editing
            && self.picker.is_none()
            && self
                .reader
                .as_ref()
                .is_some_and(|r| r.destination(true).is_some())
    }

    pub(in crate::workspace) fn revisit(
        &mut self,
        forward: bool,
        w: &mut Window,
        cx: &mut Cx,
    ) -> bool {
        if self.overlay.is_some()
            || self.editing
            || self.picker.is_some()
            || self.pending_output.is_some()
        {
            return false;
        }
        if let Some(reader) = &mut self.reader
            && reader.revisit(forward)
        {
            w.focus(&self.focus, cx);
            self.record_page(cx);
            cx.notify();
            return true;
        }
        false
    }

    pub(in crate::workspace) fn jump_choices(&self, cx: &Cx) -> Option<Div> {
        let r = self.reader.as_ref()?;
        let p = self.palette;
        if r.history.back.is_empty() && r.history.forward.is_empty() {
            return None;
        }
        let choice = |forward| {
            let page = r.destination(forward)? + 1;
            let (id, label) = if forward {
                ("forward-page", format!("Forward to {page}"))
            } else {
                ("back-page", format!("Back to {page}"))
            };
            Some(
                focusable(button(id, label, false, p).px(px(7.)).text_size(px(12.)), p).on_click(
                    cx.listener(move |s, _, w, cx| {
                        s.dismiss(w, cx);
                        s.revisit(forward, w, cx);
                    }),
                ),
            )
        };
        Some(
            row()
                .children(choice(false))
                .child(filler())
                .children(choice(true)),
        )
    }
}
