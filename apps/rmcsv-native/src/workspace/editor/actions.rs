use super::*;

impl Editor {
    pub(super) fn apply(&mut self, action: Edit, cx: &mut Cx) -> Result<()> {
        use Edit::*;
        if matches!(action, SelectAll | Clear | Annotated) {
            self.invalidate_drag();
        }
        let load_crop = matches!(action, Panel(self::Panel::Crop))
            && self.panel != self::Panel::Crop
            || matches!(action, SelectAll | Clear) && self.panel == self::Panel::Crop;
        let d = &mut self.draft;
        match action {
            Undo => {
                if let Some(previous) = self.undo.pop_back() {
                    self.redo.push(std::mem::replace(d, previous));
                    self.trim_history();
                    self.changed();
                }
            }
            Redo => {
                if let Some(next) = self.redo.pop() {
                    self.undo.push_back(std::mem::replace(d, next));
                    self.trim_history();
                    self.changed();
                }
            }
            SelectAll => d.select_range(0, d.pages.len()),
            Clear => d.select_range(0, 0),
            Panel(panel) => {
                if panel == self::Panel::Interleave && self.panel != panel {
                    self.interleave_sources = d.sources();
                }
                if self.panel != panel {
                    self.sidebar.set_offset(Point::default());
                }
                self.panel = panel;
            }
            ReverseBacks => self.reverse_backs = !self.reverse_backs,
            Before => self.before = !self.before,
            After => self.after = !self.after,
            Cycle(back) => {
                let n = self.interleave_sources.len();
                ensure!(n >= 2, "Add a second source first.");
                let (change, other) = if back {
                    (&mut self.back, &mut self.front)
                } else {
                    (&mut self.front, &mut self.back)
                };
                *change = (*change + 1) % n;
                if change == other {
                    *other = (*other + 1) % n;
                }
            }
            Annotated => {
                // Surrounding pages belong to the current arrangement, even
                // after a deletion, split, note insert or merge.
                let selected = d.annotated(self.before, self.after);
                ensure!(!selected.is_empty(), "No annotated pages in this draft.");
                d.selected = selected;
                d.anchor = d.selected.first().copied();
                d.cursor = d.anchor;
                self.reveal = d.anchor;
                self.panel = self::Panel::Arrange;
            }
            Interleave => {
                let sources = &self.interleave_sources;
                let mut next = d.clone();
                next.interleave(
                    sources.get(self.front).context("Choose a front source.")?,
                    sources
                        .get(self.back)
                        .context("Add a second source first.")?,
                    self.reverse_backs,
                )?;
                self.replace(next);
            }
            Move => {
                if d.selected.is_empty() || d.selected.len() == d.pages.len() {
                    return Ok(());
                }
                let position = self
                    .target
                    .read(cx)
                    .value()
                    .trim()
                    .parse::<usize>()
                    .context("Enter a page number.")?;
                ensure!(position > 0, "Page numbers start at 1.");
                let mut next = d.clone();
                next.move_to(position - 1)?;
                self.target.update(cx, |input, cx| input.set("", cx));
                self.replace(next);
            }
            ApplyCrop => self.apply_crop(false, cx)?,
            ResetCrop => self.apply_crop(true, cx)?,
            Duplicate => {
                let next = d.duplicate_selection()?;
                self.replace(next);
            }
            Remove | Keep | ReverseSelection | Split | Note(_) => {
                if d.selected.is_empty()
                    || (matches!(action, ReverseSelection) && d.selected.len() < 2)
                {
                    return Ok(());
                }
                let mut next = d.clone();
                match action {
                    Remove | Keep => next.retain_selection(matches!(action, Keep)),
                    ReverseSelection => next.reverse_selection(),
                    Split => next.expand(None)?,
                    Note(paper) => next.expand(Some(paper))?,
                    _ => unreachable!(),
                }
                self.replace(next);
            }
            AddReader(_) => unreachable!(),
        }
        if load_crop {
            self.load_crop(cx);
        }
        Ok(())
    }
}

impl Workspace {
    pub(in crate::workspace) fn edit(&mut self, action: Edit, cx: &mut Cx) {
        if !self.editing
            || self.progress.is_some()
            || self.pending_output.is_some()
            || self.overlay.is_some()
        {
            return;
        }
        if matches!(action, Edit::Undo | Edit::Redo)
            && let Some(editor) = &mut self.editor
            && editor.pending_crop()
        {
            if matches!(action, Edit::Redo) {
                return;
            }
            editor.load_crop(cx);
            self.error = None;
            cx.notify();
            return;
        }
        if !matches!(
            action,
            Edit::ResetCrop | Edit::ApplyCrop | Edit::Panel(Panel::Crop)
        ) && !self.finish_crop(cx)
        {
            return;
        }
        let Some(editor) = self.editor.as_mut() else {
            return;
        };
        self.error = None;
        let result = match action {
            Edit::AddReader(current) => self
                .reader_sheets(!current)
                .and_then(|(pages, _)| self.editor.as_mut().unwrap().append(pages)),
            other => editor.apply(other, cx),
        };
        self.previews.prune(cx);
        if let Err(error) = result {
            self.error = Some(error.to_string());
        }
        cx.notify();
    }
}
