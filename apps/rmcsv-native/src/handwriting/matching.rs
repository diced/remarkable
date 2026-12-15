use super::{Hit, Line, Sheet, Target, index};
use std::ops::Range;

pub(crate) struct Excerpt {
    pub text: String,
    pub emphasis: Range<usize>,
}

impl Excerpt {
    pub fn new(text: &str, folded: Range<usize>) -> Self {
        let span = original_span(text, folded);
        let from = text[..span.start]
            .char_indices()
            .rev()
            .nth(13)
            .map_or(0, |(i, _)| i);
        let to = text[span.end..]
            .char_indices()
            .nth(62)
            .map_or(text.len(), |(i, _)| span.end + i);
        let mut snippet = String::new();
        if from != 0 {
            snippet.push('…');
        }
        let offset = snippet.len() + span.start - from;
        snippet.push_str(&text[from..to]);
        if to != text.len() {
            snippet.push('…');
        }
        Self {
            text: snippet,
            emphasis: offset..offset + span.len(),
        }
    }
}

pub(super) struct Query {
    text: String,
    pub fuzzy: bool,
    pub grams: Vec<u32>,
}

impl Query {
    pub fn new(text: &str) -> Self {
        let text = text
            .split_whitespace()
            .collect::<Vec<_>>()
            .join(" ")
            .to_lowercase();
        let fuzzy =
            (6..=64).contains(&text.chars().count()) && text.chars().all(char::is_alphabetic);
        Self {
            grams: index::keys(&text, fuzzy),
            text,
            fuzzy,
        }
    }

    pub fn find(&self, target: &Target, sheet: &Sheet) -> Option<Hit> {
        if self.text.is_empty() || sheet.lines.is_empty() {
            return None;
        }
        let hit = |text: &str, span: Range<usize>, boxes: Vec<[f32; 4]>, approximate| {
            let y = boxes
                .first()
                .map_or(sheet.lines[0].y, |b| b[1] + b[3] * 0.5);
            Hit {
                book: target.id.clone(),
                revision: target.revision,
                page: sheet.page,
                excerpt: Excerpt::new(text, span),
                y,
                boxes,
                approximate,
            }
        };
        // A phrase may span several handwritten lines. Map each occurrence
        // back to the original UTF-8 word offsets before drawing any boxes.
        if let Some(start) = sheet.folded.find(&self.text) {
            let original = sheet
                .lines
                .iter()
                .map(|l| l.text.as_str())
                .collect::<Vec<_>>()
                .join(" ");
            let mut boxes = Vec::new();
            let mut lines = sheet.lines.iter();
            let mut current = lines.next()?;
            let mut offset = 0;
            let ascii = original.is_ascii();
            let mut consumed = (0, 0);
            for (at, _) in sheet.folded.match_indices(&self.text) {
                let end = at + self.text.len();
                let span = if ascii {
                    at..end
                } else {
                    // Advance through non-ASCII text once. A lowercase expansion
                    // may end inside the last original character.
                    let (byte, folded) = consumed;
                    let part = original_span(&original[byte..], at - folded..end - folded);
                    let span = byte + part.start..byte + part.end;
                    let prefix = &original[byte..span.start];
                    consumed = (
                        span.start,
                        folded
                            + prefix
                                .chars()
                                .flat_map(char::to_lowercase)
                                .map(char::len_utf8)
                                .sum::<usize>(),
                    );
                    span
                };
                while offset < span.end {
                    let end = offset + current.text.len();
                    if span.start < end {
                        current.mark(
                            span.start.saturating_sub(offset)
                                ..(span.end - offset).min(current.text.len()),
                            &mut boxes,
                        );
                    }
                    if end >= span.end {
                        break;
                    }
                    let Some(next) = lines.next() else {
                        break;
                    };
                    current = next;
                    offset = end + 1;
                }
                if boxes.len() >= 256 {
                    break;
                }
            }
            return Some(hit(&original, start..start + self.text.len(), boxes, false));
        }
        for line in sheet.lines.iter() {
            for text in &line.alternatives {
                if let Some(start) = text.to_lowercase().find(&self.text) {
                    return Some(hit(
                        text,
                        start..start + self.text.len(),
                        vec![line.bounds],
                        true,
                    ));
                }
            }
        }
        if self.fuzzy {
            for line in sheet.lines.iter() {
                let folded = line.text.to_lowercase();
                let mut offset = 0;
                for word in folded
                    .split(|c: char| !c.is_alphanumeric())
                    .filter(|w| !w.is_empty())
                {
                    let start = offset + folded[offset..].find(word)?;
                    offset = start + word.len();
                    if one_edit(&self.text, word) {
                        let mut boxes = Vec::new();
                        line.mark(original_span(&line.text, start..offset), &mut boxes);
                        return Some(hit(&line.text, start..offset, boxes, true));
                    }
                }
            }
        }
        None
    }
}

impl Line {
    fn mark(&self, span: Range<usize>, boxes: &mut Vec<[f32; 4]>) {
        let mut rect: Option<[f32; 4]> = None;
        for word in self
            .words
            .iter()
            .filter(|w| w.end > span.start && w.start < span.end)
        {
            let [x, y, w, h] = word.bounds;
            rect = Some(match rect {
                None => word.bounds,
                Some([a, b, c, d]) => [
                    x.min(a),
                    y.min(b),
                    (x + w).max(a + c) - x.min(a),
                    (y + h).max(b + d) - y.min(b),
                ],
            });
        }
        let rect = rect.unwrap_or(self.bounds);
        if boxes.last() != Some(&rect) {
            boxes.push(rect);
        }
    }
}

// One substitution, insertion or deletion. No edit matrix or short-word guesses.
fn one_edit(a: &str, b: &str) -> bool {
    if a.len().abs_diff(b.len()) > 4 {
        return false;
    }
    let mut a = a.chars();
    let mut b = b.chars();
    loop {
        let (left, right) = (a.next(), b.next());
        if left != right {
            return a.as_str() == b.as_str()
                || left.is_some_and(|c| b.as_str().strip_prefix(c) == Some(a.as_str()))
                || right.is_some_and(|c| a.as_str().strip_prefix(c) == Some(b.as_str()));
        }
        if left.is_none() {
            return false;
        }
    }
}

// A lowercase character can occupy a different number of UTF-8 bytes, or
// expand to two characters. Highlight the corresponding original letters.
fn original_span(text: &str, folded: Range<usize>) -> Range<usize> {
    if text.get(..folded.end).is_some_and(str::is_ascii) {
        return folded;
    }
    let mut start = 0;
    let mut position = 0;
    for (i, c) in text.char_indices() {
        if position <= folded.start {
            start = i;
        }
        position += c.to_lowercase().map(char::len_utf8).sum::<usize>();
        if position >= folded.end {
            return start..i + c.len_utf8();
        }
    }
    start..text.len()
}
