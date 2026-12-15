//! Single-line layout and input gestures. Keep all model offsets relative
//! to the original buffer, even when shaping only the visible neighborhood.
use super::*;

pub(super) struct FieldLine {
    text: ShapedLine,
    font: Font,
    color: u32,
    origin: Point<Pixels>,
    span: Range<usize>,
}

impl FieldLine {
    fn x(&self, index: usize) -> Pixels {
        let local = index.saturating_sub(self.span.start);
        if local >= self.text.len() {
            self.text.width()
        } else {
            self.text.x_for_index(local)
        }
    }

    // GPUI shapes every supplied glyph, including those outside the mask.
    // Leave a generous margin on both sides and move in blocks so ordinary
    // arrow movement and dragging reuse the shaped line.
    fn span(text: &str, caret: usize, width: Pixels) -> Range<usize> {
        let block = (f32::from(width) as usize * 2).max(1024);
        if text.len() <= 3 * block {
            return 0..text.len();
        }
        let start = (caret / block).saturating_sub(1) * block;
        let start = start.min(text.len() - 3 * block);
        text.floor_char_boundary(start)..text.ceil_char_boundary(start + 3 * block)
    }
}

impl TextInput {
    fn display_index(&self, n: usize) -> usize {
        if self.secret {
            self.buffer[..n].graphemes(true).count() * '•'.len_utf8()
        } else {
            n
        }
    }
    pub(super) fn screen_x(&self, byte: usize) -> Option<Pixels> {
        let line = self.line.as_deref()?;
        Some(line.origin.x + line.x(self.display_index(byte)))
    }

    pub(super) fn hit(&self, x: Pixels, word: bool) -> usize {
        let Some(field) = self.line.as_deref() else {
            return 0;
        };
        if self.buffer.is_empty() {
            return 0;
        }
        let line = &field.text;
        let x = x - field.origin.x;
        let index = if word {
            line.index_for_x(x).unwrap_or(line.len().saturating_sub(1))
        } else {
            line.closest_index_for_x(x)
        };
        if self.secret {
            return self
                .buffer
                .grapheme_indices(true)
                .nth(index / '•'.len_utf8())
                .map_or(self.buffer.len(), |(i, _)| i);
        }
        // GPUI returns the end for clicks anywhere inside the final glyph
        // of a multi-character line. Keep the left half before that glyph.
        if index == line.len()
            && x < line.width()
            && let Some((last, _)) = line.text.grapheme_indices(true).next_back()
            && x < (field.x(field.span.start + last) + line.width()) / 2.
        {
            return field.span.start + last;
        }
        let i = self.buffer.floor_char_boundary(field.span.start + index);
        let mut cursor = GraphemeCursor::new(i, self.buffer.len(), true);
        if cursor.is_boundary(&self.buffer, 0).unwrap_or(true) {
            i
        } else {
            cursor
                .prev_boundary(&self.buffer, 0)
                .ok()
                .flatten()
                .unwrap_or(0)
        }
    }

    fn drag_selection(&mut self, e: &MouseMoveEvent, w: &mut Window, cx: &mut Context<Self>) {
        if self.dragging && e.dragging() && self.focus.is_focused(w) {
            let caret = self.hit(e.position.x, false);
            if caret != self.caret {
                self.caret = caret;
                self.selection_changed(w, cx);
            }
        }
    }

    fn paint(&mut self, b: Bounds<Pixels>, p: Palette, w: &mut Window, cx: &mut Context<Self>) {
        let empty = self.buffer.is_empty();
        let color = if empty { p.muted } else { p.text };
        let font = w.text_style().font();
        let focused = self.focus.is_focused(w);
        let span = if self.secret || empty {
            0..self.buffer.len()
        } else {
            FieldLine::span(
                &self.buffer,
                if focused { self.caret } else { 0 },
                b.size.width,
            )
        };
        if self
            .line
            .as_ref()
            .is_none_or(|old| old.font != font || old.color != color || old.span != span)
        {
            let displayed: SharedString = if empty {
                self.label.into()
            } else if self.secret {
                "•".repeat(self.buffer.graphemes(true).count()).into()
            } else {
                SharedString::new(&self.buffer[span.clone()])
            };
            let run = TextRun {
                font: font.clone(),
                color: rgb(color).into(),
                len: displayed.len(),
                underline: None,
                background_color: None,
                strikethrough: None,
            };
            let text = w.text_system().shape_line(displayed, px(13.), &[run], None);
            let next = Box::new(FieldLine {
                text,
                font,
                color,
                origin: b.origin,
                span,
            });
            if let Some(old) = &self.line
                && old.span.start != next.span.start
            {
                // Keep overlapping text stationary as the displayed block changes.
                let anchor = old.span.start.max(next.span.start);
                self.scroll += next.x(anchor) - old.x(anchor);
            }
            self.line = Some(next);
        }
        let line = self.line.as_ref().unwrap();
        let caret = line.x(self.display_index(self.caret));
        let width = (b.size.width - px(2.)).max(px(0.));
        let margin = px(12.).min(width / 2.);
        self.scroll = if !focused && !self.secret {
            px(0.)
        } else {
            self.scroll
                .max(caret + margin - width)
                .min(caret - margin)
                .min(line.text.width() - width)
                .max(px(0.))
        };
        let origin = point(b.left() - self.scroll, b.top());
        if focused {
            w.handle_input(&self.focus, ElementInputHandler::new(b, cx.entity()), cx);
            if self.dragging {
                // The div's hover handler stops at its edge. Keep extending
                // an active selection outside the field until button-up.
                let drag = cx.listener(Self::drag_selection);
                w.on_mouse_event(move |e: &MouseMoveEvent, phase, w, cx| {
                    if phase.capture() {
                        drag(e, w, cx);
                    }
                });
            }
            let end = line.x(self.display_index(self.anchor));
            let color: Hsla = if end == caret {
                rgb(p.accent).into()
            } else {
                rgb(p.selection).into()
            };
            let rect = Bounds::new(
                point(origin.x + caret.min(end), b.top()),
                size((end - caret).abs().max(px(1.)), b.size.height),
            );
            w.paint_quad(fill(rect.intersect(&b), color));
            if let Some(mark) = &self.composing {
                let start = line.x(self.display_index(mark.start));
                let end = line.x(self.display_index(mark.end));
                let underline = Bounds::new(
                    point(origin.x + start.min(end), b.bottom() - px(1.)),
                    size((end - start).abs(), px(1.)),
                );
                w.paint_quad(fill(underline.intersect(&b), rgb(p.accent)));
            }
        }
        let line = self.line.as_mut().unwrap();
        line.origin = origin;
        let _ = line
            .text
            .paint(origin, b.size.height, TextAlign::Left, None, w, cx);
    }
}

impl Focusable for TextInput {
    fn focus_handle(&self, _: &App) -> FocusHandle {
        self.focus.clone()
    }
}
impl Render for TextInput {
    fn render(&mut self, w: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let p = self.appearance.palette(w);
        let focus = self.focus.is_focused(w);
        let view = cx.entity();
        div()
            .id("input")
            .track_focus(&self.focus)
            .key_context("TextInput")
            .role(if self.secret {
                Role::PasswordInput
            } else {
                Role::TextInput
            })
            .aria_label(self.label)
            .when(w.is_a11y_active() && !self.secret, |element| {
                element.aria_value(self.buffer.clone())
            })
            .w_full()
            .min_w_0()
            .h(px(28.))
            .px(px(7.))
            .flex()
            .items_center()
            .cursor_text()
            .bg(rgb(p.bg))
            .border_1()
            .rounded(px(5.))
            .border_color(rgb(if focus { p.accent } else { p.line }))
            .on_action(cx.listener(|s, _: &crate::SelectAll, w, cx| {
                cx.stop_propagation();
                s.select_all(w, cx)
            }))
            .on_action(cx.listener(|s, _: &crate::Undo, w, cx| s.undo(false, w, cx)))
            .on_action(cx.listener(|s, _: &crate::Redo, w, cx| s.undo(true, w, cx)))
            .on_action(cx.listener(|s, _: &DeleteToStart, w, cx| {
                cx.stop_propagation();
                s.delete_to(0, w, cx)
            }))
            .on_action(cx.listener(|s, _: &Copy, _, cx| s.copy_selection(cx)))
            .on_action(cx.listener(|s, _: &Cut, w, cx| {
                if !s.secret && s.anchor != s.caret {
                    s.copy_selection(cx);
                    s.replace(s.selected(), "", Edit::Command, w, cx);
                }
            }))
            .on_action(cx.listener(|s, _: &Paste, w, cx| {
                if let Some(text) = cx.read_from_clipboard().and_then(|x| x.text()) {
                    let text = Zeroizing::new(text);
                    s.replace(s.input_span(None), &text, Edit::Command, w, cx);
                }
            }))
            .on_key_down(cx.listener(Self::on_key))
            .on_mouse_down(
                MouseButton::Left,
                cx.listener(|s, e: &MouseDownEvent, w, cx| {
                    let preselected = !e.modifiers.shift
                        && !s.focus.is_focused(w)
                        && s.anchor == 0
                        && s.caret == s.buffer.len();
                    w.focus(&s.focus, cx);
                    s.composing = None;
                    s.dragging = e.click_count == 1;
                    if e.click_count >= 3 || preselected || (s.secret && e.click_count == 2) {
                        s.select_all(w, cx);
                    } else if e.click_count == 2 {
                        let i = s.hit(e.position.x, true);
                        if let Some((start, word)) = s
                            .buffer
                            .split_word_bound_indices()
                            .find(|(start, word)| i < *start + word.len())
                        {
                            s.anchor = start;
                            s.caret = start + word.len();
                            s.selection_changed(w, cx);
                        }
                    } else {
                        s.caret = s.hit(e.position.x, false);
                        if !e.modifiers.shift {
                            s.anchor = s.caret;
                        }
                        s.selection_changed(w, cx);
                    }
                }),
            )
            .on_mouse_up(
                MouseButton::Left,
                cx.listener(|s, _, _, _| s.dragging = false),
            )
            .on_mouse_up_out(
                MouseButton::Left,
                cx.listener(|s, _, _, _| s.dragging = false),
            )
            .child(
                div().w_full().h(px(18.)).overflow_hidden().child(
                    canvas(
                        |_, _, _| (),
                        move |b, _, w, cx| view.update(cx, |s, cx| s.paint(b, p, w, cx)),
                    )
                    .size_full(),
                ),
            )
    }
}
