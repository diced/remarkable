//! PDF tool choices and controls shared by the tabs and sidebar.
use super::*;

pub(super) const SIDEBAR: f32 = 214.;

pub(super) fn pair(left: Stateful<Div>, right: Stateful<Div>) -> Div {
    row().gap(px(6.)).child(left.flex_1()).child(right.flex_1())
}

impl Workspace {
    pub(super) fn edit_control(
        &self,
        text: &'static str,
        action: Edit,
        enabled: bool,
        cx: &mut Cx,
    ) -> Stateful<Div> {
        let p = self.palette;
        let enabled = enabled
            && self.progress.is_none()
            && self.pending_output.is_none()
            && (matches!(action, Edit::ResetCrop)
                || self
                    .editor
                    .as_ref()
                    .is_none_or(|e| !e.pending_crop() || e.crop_input.is_ok()));
        let toggled = self.editor.as_ref().and_then(|e| match action {
            Edit::Panel(panel) => Some(e.panel == panel),
            Edit::Before => Some(e.before),
            Edit::After => Some(e.after),
            Edit::ReverseBacks => Some(e.reverse_backs),
            _ => None,
        });
        row()
            .id(text)
            .h(px(27.))
            .flex_shrink_0()
            .px(px(8.))
            .gap(px(4.))
            .text_size(px(12.))
            .rounded(px(5.))
            .role(Role::Button)
            .aria_label(text)
            .when_some(toggled, |s, active| {
                s.aria_toggled(active.into())
                    .when(active, |s| s.bg(rgb(p.selection)).text_color(rgb(p.accent)))
                    .when(!matches!(action, Edit::Panel(_)), |s| {
                        s.child(check_mark(active, p))
                    })
            })
            .when(toggled.is_none(), |s| {
                s.bg(rgb(p.bg))
                    .border_1()
                    .border_color(rgb(p.line))
                    .justify_center()
            })
            .when(!enabled, |s| s.opacity(0.48))
            .when(enabled, |s| {
                focusable(s, p)
                    .cursor_pointer()
                    .hover(move |s| s.bg(rgb(p.hover)))
                    .on_click(cx.listener(move |s, event: &ClickEvent, w, cx| {
                        if matches!(event, ClickEvent::Mouse(_)) {
                            w.focus(&s.focus, cx);
                        }
                        if matches!(action, Edit::Panel(Panel::Library)) {
                            s.find_source(w, cx);
                        } else {
                            s.edit(action, cx);
                        }
                    }))
            })
            .child(text)
    }

    fn arrange_panel(&self, editor: &Editor, cx: &mut Cx) -> Div {
        let p = self.palette;
        let count = editor.draft.pages.len();
        let selected = editor.draft.selected.len();
        let movable = selected > 0 && selected < count;
        let fits = count + selected <= MAX_PAGES;
        let describe = |button: Stateful<Div>, hint: &'static str| {
            button
                .aria_description(hint)
                .tooltip(move |_, cx| cx.new(|_| Tip(hint.into(), p)).into())
        };
        let duplicate = describe(
            self.edit_control("Duplicate", Edit::Duplicate, selected > 0 && fits, cx),
            if !fits {
                PAGE_LIMIT
            } else if cfg!(windows) {
                "Insert copies after the last selected page  Ctrl+D"
            } else {
                "Insert copies after the last selected page  ⌘D"
            },
        );
        let reverse = describe(
            self.edit_control("Reverse", Edit::ReverseSelection, selected > 1, cx),
            "Reverse selected pages and leave other pages in place.",
        );
        let position = if movable {
            format!("Move to position (1–{})", count - selected + 1)
        } else {
            "Move selection to position".to_owned()
        };
        column()
            .gap(px(5.))
            .child(label(position, p))
            .child(
                row()
                    .gap(px(5.))
                    .child(div().flex_1().child(editor.target.clone()))
                    .child(self.edit_control("Move", Edit::Move, movable, cx)),
            )
            .child(pair(duplicate, reverse))
            .child(self.edit_control("Split left and right", Edit::Split, selected > 0, cx))
            .child(label(
                if cfg!(windows) {
                    "Drag to reorder. Shift selects a range. Ctrl toggles pages."
                } else {
                    "Drag to reorder. Shift selects a range. ⌘ toggles pages."
                },
                p,
            ))
    }

    pub(super) fn editor_panel(&self, cx: &mut Cx) -> Div {
        let p = self.palette;
        let editor = self.editor.as_ref().unwrap();
        let selected = !editor.draft.selected.is_empty();
        let panel = column().gap(px(5.));
        match editor.panel {
            Panel::Arrange => self.arrange_panel(editor, cx),
            Panel::Crop if !selected => panel.child(label("Select pages to crop.", p)),
            Panel::Crop => {
                let mut panel = panel.child(label("Margins (%)", p));
                if editor.mixed_margins {
                    panel = panel.child(label(
                        "Mixed margins. Applying replaces them on all selected pages.",
                        p,
                    ));
                }
                for (name, field) in ["Left", "Top", "Right", "Bottom"]
                    .into_iter()
                    .zip(&editor.margins)
                {
                    panel = panel.child(
                        row()
                            .justify_between()
                            .child(name)
                            .child(div().w(px(84.)).child(field.clone())),
                    );
                }
                let apply =
                    editor.crop_input.is_ok() && (editor.mixed_margins || editor.pending_crop());
                let reset = editor.mixed_margins
                    || editor.pending_crop()
                    || editor.initial_margins != [0.; 4];
                panel
                    .when_some(editor.crop_input.err(), |panel, message| {
                        panel.child(label(message, p).text_color(rgb(p.warning)))
                    })
                    .child(
                        row()
                            .child(self.edit_control("Apply crop", Edit::ApplyCrop, apply, cx))
                            .child(self.edit_control("Reset", Edit::ResetCrop, reset, cx)),
                    )
                    .child(label("Margins apply when you change selection. Cropped content stays in the file.", p))
            }
            Panel::Notes => panel
                .child(label("Insert a note after each selected page.", p))
                .child(self.edit_control("Lined note", Edit::Note(Paper::Lined), selected, cx))
                .child(self.edit_control("Blank note", Edit::Note(Paper::Blank), selected, cx)),
            Panel::Marked => panel
                .child(label("Include neighboring pages", p))
                .child(self.edit_control("Page before", Edit::Before, true, cx))
                .child(self.edit_control("Page after", Edit::After, true, cx))
                .child(self.edit_control("Select annotated", Edit::Annotated, true, cx)),
            Panel::Interleave => {
                let sources = &editor.interleave_sources;
                if sources.len() < 2 {
                    return panel.child(label("Add a second source to interleave scans.", p));
                }
                let mut panel = panel;
                for (label_text, index, back) in [
                    ("Fronts", editor.front, false),
                    ("Backs", editor.back, true),
                ] {
                    let Some(src) = sources.get(index) else {
                        continue;
                    };
                    let name = format!("{} · {}", index + 1, src.name);
                    panel = panel.child(label(label_text, p)).child(
                        focusable(row().id(label_text), p)
                            .role(Role::Button)
                            .aria_label(format!("{label_text} · {name}"))
                            .gap(px(4.))
                            .h(px(28.))
                            .px(px(6.))
                            .bg(rgb(p.bg))
                            .rounded(px(5.))
                            .cursor_pointer()
                            .hover(move |s| s.bg(rgb(p.hover)))
                            .child(div().flex_1().min_w_0().truncate().child(name.clone()))
                            .tooltip(move |_, cx| cx.new(|_| Tip(name.clone(), p)).into())
                            .child(icon("Sync", 14., p.muted))
                            .on_click(
                                cx.listener(move |s, _, _, cx| s.edit(Edit::Cycle(back), cx)),
                            ),
                    );
                }
                panel
                    .child(self.edit_control("Reverse backs", Edit::ReverseBacks, true, cx))
                    .child(self.edit_control("Interleave pages", Edit::Interleave, true, cx))
            }
            Panel::Library => self.source_list(editor, cx),
        }
    }
}
