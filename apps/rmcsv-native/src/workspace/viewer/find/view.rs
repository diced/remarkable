use super::*;

const ROW: f32 = 70.;

impl Find {
    fn label(&self, page: usize) -> String {
        match self.pages.len() {
            0 if self.busy() => "Searching…".into(),
            0 if self.message.is_some() => self.message.unwrap().into(),
            0 if !self.include_ink
                && self
                    .results
                    .as_ref()
                    .is_some_and(|r| !r.has_text && r.warning.is_none()) =>
            {
                "No searchable text".into()
            }
            0 => "No matching pages".into(),
            1 => "1 page".into(),
            count => match self.pages.binary_search(&page) {
                Ok(i) => format!("{} of {count} pages", i + 1),
                Err(_) => format!("{count} pages"),
            },
        }
    }
}

impl Workspace {
    pub(in crate::workspace::viewer) fn find_panel(
        &self,
        find: &Find,
        page: usize,
        cx: &mut Cx,
    ) -> Div {
        let p = self.palette;
        let controls = row()
            .gap(px(4.))
            .child(div().flex_1().min_w_0().child(find.field.clone()))
            .child(self.toolbar_button(
                glyph("close-find", "X", "Close Find", p),
                true,
                cx,
                Self::close_find,
            ));
        let count = find.pages.len();
        let hint = find.query.borrow().is_empty() && find.message.is_none();
        let mut panel = column()
            .w(px(WIDTH))
            .h_full()
            .flex_shrink_0()
            .bg(rgb(p.panel))
            .border_r_1()
            .border_color(rgb(p.line))
            .child(
                column()
                    .pt(px(9.))
                    .px(px(8.))
                    .gap(px(3.))
                    .flex_shrink_0()
                    .child(controls)
                    .when(find.has_ink, |s| {
                        s.child(
                            focusable(checkbox("Include handwriting", find.include_ink, p), p)
                                .on_click(cx.listener(|s, _, w, cx| s.toggle_handwriting(w, cx))),
                        )
                    })
                    .when(hint, |s| {
                        let tip = if find.include_ink {
                            "Handwriting is read on this device."
                        } else {
                            "Search typed notes and PDF text."
                        };
                        s.child(label(tip, p).pt(px(3.)))
                    })
                    .when(find.ink.busy(), |s| {
                        let progress = &find.ink.progress;
                        let status = if progress.total > 0 {
                            format!(
                                "Reading page {} of {}",
                                (progress.scanned + 1).min(progress.total),
                                progress.total
                            )
                        } else {
                            "Reading handwriting…".to_owned()
                        };
                        s.child(label(status, p).truncate())
                    })
                    .when(!hint, |s| {
                        s.child(
                            row()
                                .h(px(30.))
                                .pl(px(2.))
                                .gap(px(1.))
                                .child(label(find.label(page), p).truncate().flex_1())
                                .when(count > 0, |s| {
                                    s.child(self.toolbar_button(
                                        glyph(
                                            "export-found",
                                            "Download",
                                            "Export matching pages",
                                            p,
                                        ),
                                        self.progress.is_none() && !find.busy(),
                                        cx,
                                        Self::export_matches,
                                    ))
                                    .children(
                                        [
                                            ("ArrowUp", "Previous match", true),
                                            ("ArrowDown", "Next match", false),
                                        ]
                                        .map(
                                            |(image, title, backwards)| {
                                                self.toolbar_button(
                                                    glyph(title, image, title, p),
                                                    true,
                                                    cx,
                                                    move |s, _, cx| s.step_match(backwards, cx),
                                                )
                                            },
                                        ),
                                    )
                                }),
                        )
                    })
                    .when_some(find.coverage_warning(), |s, warning| {
                        s.child(
                            label(warning.to_owned(), p)
                                .text_color(rgb(p.warning))
                                .pb(px(5.)),
                        )
                    }),
            );
        if count != 0 {
            let list = uniform_list(
                "find-pages",
                count,
                cx.processor(|s, rows: std::ops::Range<usize>, _, cx| {
                    rows.map(|i| s.find_row(i, cx)).collect::<Vec<_>>()
                }),
            );
            panel = panel.child(scroll_list("find-scroll", list, &find.scroll, p).flex_1());
        }
        panel
    }

    fn find_row(&self, i: usize, cx: &Cx) -> Stateful<Div> {
        let p = self.palette;
        let r = self.reader.as_ref().unwrap();
        let find = r.find.as_ref().unwrap();
        let index = find.pages[i];
        let hit = find.match_on(index).unwrap();
        let page = format!("Page {}{}", index + 1, hit.suffix);
        let selected = r.page == index;
        let text = ink::highlighted(hit.excerpt, p);
        column()
            .id(("find-result", index))
            .role(Role::Button)
            .aria_label(format!("{page}, {}", hit.excerpt.text))
            .aria_selected(selected)
            .cursor_pointer()
            .w_full()
            .h(px(ROW))
            .gap(px(2.))
            .justify_center()
            .pl(px(12.))
            .pr(px(15.))
            .border_b_1()
            .border_color(rgb(p.line))
            .when(selected, |s| s.bg(rgb(p.selection)))
            .when(!selected, |s| s.hover(move |s| s.bg(rgb(p.hover))))
            .child(label(page, p).font_weight(FontWeight::SEMIBOLD))
            .child(
                div()
                    .text_size(px(12.))
                    .line_height(px(16.))
                    .line_clamp(2)
                    .child(text),
            )
            .on_click(cx.listener(move |s, _, w, cx| {
                w.focus(&s.focus, cx);
                if let Some(find) = s.find_mut()
                    && let Ok(row) = find.pages.binary_search(&index)
                {
                    s.show_match(row, cx);
                }
            }))
    }
}
