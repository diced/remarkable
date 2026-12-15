use super::*;

impl Workspace {
    fn edit_sheet(&self, request: &EditRequest, cx: &mut Cx) -> Div {
        let p = self.palette;
        let (title, action) = request.op.labels();
        let stale = self
            .session
            .read(cx)
            .library()
            .is_some_and(|lib| request.folder_changed(lib));
        let input = self.value.read(cx).value().trim();
        let jumping = request.op == Operation::Page;
        let count = self.reader.as_ref().map_or(0, |r| r.doc.pages.len());
        let ready = request.ready()
            && !stale
            && match request.op {
                Operation::Page => page_index(input, count).is_some(),
                Operation::Rename | Operation::New => !input.is_empty(),
                _ => true,
            };
        let error = if stale {
            Some(EditRequest::FOLDER_CHANGED.to_string())
        } else if jumping && !input.is_empty() && !ready {
            Some(format!("Enter a number from 1 to {count}."))
        } else {
            request.error.clone()
        };
        let mut body = column()
            .w(px(if jumping { 236. } else { 360. }))
            .gap(px(12.))
            .child(div().font_weight(FontWeight::SEMIBOLD).child(title));
        body = match request.op {
            Operation::Move | Operation::Restore => body
                .child(label(request.target_label(), p).truncate())
                .when(request.searchable, |body| body.child(self.value.clone()))
                .child(self.folder_choices(request, cx)),
            Operation::Trash => body
                .child(div().truncate().child(request.target_label()))
                .when(request.targets.iter().any(|d| d.kind == "folder"), |s| {
                    s.child(label("Selected folders include all their contents.", p))
                }),
            Operation::Page => body
                .child(
                    row()
                        .gap(px(8.))
                        .child(div().min_w_0().flex_1().child(self.value.clone()))
                        .child(label(format!("of {count}"), p)),
                )
                .children(self.jump_choices(cx)),
            _ => body.child(self.value.clone()),
        };
        body.when_some(error, |s, message| {
            s.child(label(message, p).text_color(rgb(p.warning)))
        })
        .child(
            row()
                .justify_end()
                .gap(px(7.))
                .child(
                    focusable(button("cancel", "Cancel", false, p), p)
                        .on_click(cx.listener(|s, _, w, cx| s.dismiss(w, cx))),
                )
                .child(
                    button("confirm", action, true, p)
                        .when(!ready, |s| s.cursor_default().opacity(0.45))
                        .when(ready, |s| {
                            focusable(s, p).on_click(cx.listener(|s, _, w, cx| s.confirm(w, cx)))
                        }),
                ),
        )
    }

    pub(in crate::workspace) fn overlay_view(
        &self,
        overlay: &Overlay,
        w: &mut Window,
        cx: &mut Cx,
    ) -> Div {
        let p = self.palette;
        let menu = matches!(overlay, Overlay::Context(_) | Overlay::Filter(_));
        let panel = column()
            .id("workspace-sheet")
            .track_focus(&self.sheet_focus)
            .tab_group()
            .role(if menu { Role::Menu } else { Role::Dialog })
            .max_h(w.viewport_size().height - px(24.))
            .overflow_y_scroll()
            .occlude()
            .bg(rgb(p.bg))
            .shadow_lg()
            .border_1()
            .border_color(rgb(p.line))
            .rounded(px(9.));
        let panel = match overlay {
            Overlay::Context(pos) | Overlay::Filter(pos) => {
                let (items, width) = if matches!(overlay, Overlay::Context(_)) {
                    (self.menu(w, cx), CONTEXT_WIDTH)
                } else {
                    (self.filter_rows(cx), 146.)
                };
                anchored()
                    .position(*pos)
                    .snap_to_window_with_margin(px(5.))
                    .child(panel.w(px(width)).p(px(5.)).child(items))
                    .into_any_element()
            }
            // Anchor the search field at the same height as the list grows.
            // Only the sheet occludes clicks, so the empty area still dismisses it.
            Overlay::QuickOpen(picker) => column()
                .h(px(350.))
                .max_h(w.viewport_size().height - px(24.))
                .child(panel.p(px(10.)).child(self.quick_open_view(picker, cx)))
                .into_any_element(),
            Overlay::Operation(request) => panel
                .p(px(16.))
                .child(self.edit_sheet(request, cx))
                .into_any_element(),
            Overlay::Clipboard(focus) => panel
                .p(px(16.))
                .child(self.clipboard_sheet(focus, cx))
                .into_any_element(),
            // Keep the tabs in place while measuring storage or changing pages.
            Overlay::Settings(focus) => column()
                .when(self.signed_in, |c| {
                    c.min_h((w.viewport_size().height - px(24.)).min(px(498.)))
                })
                .child(panel.p(px(16.)).child(self.preferences(focus, cx)))
                .into_any_element(),
        };
        row()
            .absolute()
            .inset_0()
            .justify_center()
            .child(
                div()
                    .absolute()
                    .inset_0()
                    .occlude()
                    .when(!menu, |s| s.bg(rgba(0x0a101f33)))
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(|s, _, w, cx| s.dismiss(w, cx)),
                    )
                    .on_mouse_down(
                        MouseButton::Right,
                        cx.listener(|s, _, w, cx| s.dismiss(w, cx)),
                    ),
            )
            .child(panel)
    }
}
