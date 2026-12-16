use super::*;

impl Workspace {
    fn sheet(&mut self, i: usize, w: &mut Window, cx: &mut Cx) -> AnyElement {
        let Some(r) = &self.reader else {
            return div().into_any();
        };
        let Some(page) = r.doc.pages.get(i) else {
            return div().into_any();
        };
        let (width, height) = r.layout.page_size(page);
        let highlights = r.highlights(i);
        let img = self
            .preview(r.doc.clone(), i, width, height, w, cx)
            .when_some(highlights, |sheet, layer| sheet.relative().child(layer));
        row()
            .w_full()
            .justify_center()
            .py(px(GAP))
            .on_scroll(cx.listener(|s, event: &ScrollEvent, _, cx| {
                let delta = event.delta.pixel_delta(px(20.));
                if cfg!(windows) && event.modifiers.control && delta.y != px(0.) {
                    let factor = (f32::from(delta.y) / 300.).clamp(-0.7, 0.7).exp();
                    s.reader_zoom(factor, Some(event.position), cx);
                    cx.stop_propagation();
                    return;
                }
                if let Some(reader) = &mut s.reader {
                    let previous = reader.position();
                    reader.scroll(delta);
                    cx.stop_propagation();
                    if previous == reader.position() {
                        return;
                    }
                    if delta.x.abs().max(delta.y.abs()) >= px(64.)
                        || reader.preview_settle.is_some()
                    {
                        reader.defer_detail(cx);
                    }
                    s.record_page(cx);
                    cx.notify();
                }
            }))
            .child(img.shadow_sm())
            .into_any()
    }

    pub(in crate::workspace) fn viewer(&mut self, w: &mut Window, cx: &mut Cx) -> Div {
        let p = self.palette;
        let r = self.reader.as_mut().unwrap();
        let previous = r.layout;
        let matching = r.pending_match.is_some();
        let count = r.doc.pages.len();
        let rail = r.rail && r.find.is_none() && !r.quick && count > 1;
        let sidebar = if r.find.is_some() {
            find::WIDTH
        } else if rail {
            THUMBNAIL_RAIL
        } else {
            0.
        };
        r.resize(w.viewport_size(), sidebar);
        r.reveal_match();
        if matching || (previous != Layout::default() && previous != r.layout) {
            self.record_page(cx);
        }
        let r = self.reader.as_ref().unwrap();
        let content_width = r.layout.content_width;
        let pages = r.pages.clone();
        let horizontal = r.horizontal.clone();
        let mut contents = row().flex_1().min_h_0().min_w_0().bg(rgb(p.canvas));
        if let Some(find) = &r.find {
            contents = contents.child(self.find_panel(find, r.page, cx));
        } else if rail {
            contents = contents.child(self.thumbnails(r, cx));
        }
        if count == 0 {
            let message = r
                .doc
                .preview_error
                .as_deref()
                .unwrap_or("No preview available yet.");
            let available = r.doc.has_original_pdf() || r.doc.has_epub() || r.doc.has_archive();
            contents = contents.child(
                column()
                    .flex_1()
                    .items_center()
                    .justify_center()
                    .gap(px(10.))
                    .child(label(message.to_owned(), p))
                    .when(available, |s| {
                        s.child(
                            focusable(button("export-original", "Export…", false, p), p)
                                .on_click(cx.listener(|s, _, w, cx| s.export(w, cx))),
                        )
                    }),
            );
        } else {
            contents = contents.child(
                div()
                    .id("page-area")
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(|s, _, w, cx| {
                            if let Some(reader) = &mut s.reader
                                && reader.quick_match.take().is_some()
                            {
                                cx.notify();
                            }
                            w.focus(&s.focus, cx);
                        }),
                    )
                    .flex_1()
                    .min_w_0()
                    .h_full()
                    .overflow_x_scroll()
                    .restrict_scroll_to_axis()
                    .track_scroll(&horizontal)
                    .on_pinch(cx.listener(|s, e: &PinchEvent, _, cx| {
                        s.reader_zoom((1. + e.delta).clamp(0.5, 2.), Some(e.position), cx);
                        cx.stop_propagation()
                    }))
                    .child(
                        list(pages, cx.processor(|s, i, w, cx| s.sheet(i, w, cx)))
                            .w(px(content_width + SIDE * 2.))
                            .h_full(),
                    ),
            );
        }
        column()
            .size_full()
            .child(self.reader_bar(w, rail, cx))
            .child(contents)
    }
}
