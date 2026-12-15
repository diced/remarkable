//! UTF-16 selections and composition for the platform text services.
use super::*;

// A partial surrogate pair expands to the entire character. An insertion
// point inside the pair stays empty, at the beginning of that character.
pub(super) fn byte_range(text: &str, units: Range<usize>) -> Range<usize> {
    // In a numeric page list each byte is one UTF-16 unit. Check only
    // the requested prefix, which may end inside a multibyte character.
    let start = units.start.min(text.len());
    let end = units.end.clamp(start, text.len());
    if text.as_bytes()[..end].is_ascii() {
        return start..end;
    }
    let mut offset = 0;
    let mut start = None;
    for (i, ch) in text.char_indices() {
        if offset + ch.len_utf16() > units.start {
            let first = *start.get_or_insert(i);
            if units.is_empty() || offset >= units.end {
                return first..i;
            }
        }
        offset += ch.len_utf16();
    }
    start.unwrap_or(text.len())..text.len()
}

fn utf16_len(text: &str) -> usize {
    if text.is_ascii() {
        text.len()
    } else {
        text.encode_utf16().count()
    }
}

impl TextInput {
    fn native_range(&self, r: Range<usize>) -> Range<usize> {
        let start = utf16_len(&self.buffer[..r.start]);
        start..start + utf16_len(&self.buffer[r])
    }
}

impl EntityInputHandler for TextInput {
    fn text_for_range(
        &mut self,
        r: Range<usize>,
        actual: &mut Option<Range<usize>>,
        _: &mut Window,
        _: &mut Context<Self>,
    ) -> Option<String> {
        let bytes = byte_range(&self.buffer, r);
        *actual = Some(self.native_range(bytes.clone()));
        let s = &self.buffer[bytes];
        Some(if self.secret {
            "•".repeat(s.encode_utf16().count())
        } else {
            s.into()
        })
    }
    fn selected_text_range(
        &mut self,
        _: bool,
        _: &mut Window,
        _: &mut Context<Self>,
    ) -> Option<UTF16Selection> {
        Some(UTF16Selection {
            range: self.native_range(self.selected()),
            reversed: self.anchor > self.caret,
        })
    }
    fn set_selected_text_range(&mut self, r: Range<usize>, w: &mut Window, cx: &mut Context<Self>) {
        let span = byte_range(&self.buffer, r);
        self.anchor = span.start;
        self.caret = span.end;
        self.selection_changed(w, cx);
    }
    fn text_length_utf16(&mut self, _: &mut Window, _: &mut Context<Self>) -> Option<usize> {
        Some(utf16_len(&self.buffer))
    }
    fn marked_text_range(&self, _: &mut Window, _: &mut Context<Self>) -> Option<Range<usize>> {
        self.composing.clone().map(|r| self.native_range(r))
    }
    fn unmark_text(&mut self, w: &mut Window, cx: &mut Context<Self>) {
        self.composing = None;
        self.selection_changed(w, cx);
    }
    fn replace_text_in_range(
        &mut self,
        r: Option<Range<usize>>,
        s: &str,
        w: &mut Window,
        cx: &mut Context<Self>,
    ) {
        self.replace(self.input_span(r), s, Edit::Typing, w, cx);
    }
    fn replace_and_mark_text_in_range(
        &mut self,
        r: Option<Range<usize>>,
        s: &str,
        selection: Option<Range<usize>>,
        w: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let selection = selection.unwrap_or_else(|| {
            let end = s.encode_utf16().count();
            end..end
        });
        self.replace(self.input_span(r), s, Edit::Mark(selection), w, cx);
    }
    fn bounds_for_range(
        &mut self,
        r: Range<usize>,
        b: Bounds<Pixels>,
        _: &mut Window,
        _: &mut Context<Self>,
    ) -> Option<Bounds<Pixels>> {
        let r = byte_range(&self.buffer, r);
        let (start, end) = (self.screen_x(r.start)?, self.screen_x(r.end)?);
        Some(Bounds::from_corners(
            point(start.min(end), b.top()),
            point(start.max(end), b.bottom()),
        ))
    }
    fn character_index_for_point(
        &mut self,
        pt: Point<Pixels>,
        _: &mut Window,
        _: &mut Context<Self>,
    ) -> Option<usize> {
        Some(utf16_len(&self.buffer[..self.hit(pt.x, false)]))
    }
}
