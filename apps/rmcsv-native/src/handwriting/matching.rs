use super::{Hit, Line, Sheet, Target, index};

include!("../../../../services/rmcsv/search/matching.rs");

impl Query {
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
        let mut matches = self.matches(&sheet.folded);
        if let Some(first) = matches.next() {
            let start = first.start;
            let original = index::sheet_text(&sheet.lines);
            let mut boxes = Vec::new();
            let mut lines = sheet.lines.iter();
            let mut current = lines.next()?;
            let mut offset = 0;
            let ascii = original.is_ascii();
            let mut consumed = (0, 0);
            for occurrence in std::iter::once(first).chain(matches) {
                let (at, end) = (occurrence.start, occurrence.end);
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
        let matched = self.approximate(
            sheet
                .lines
                .iter()
                .map(|line| (line.text.as_str(), line.alternatives.as_slice())),
            true,
        )?;
        let line = &sheet.lines[matched.line];
        let mut boxes = Vec::new();
        if matched.alternative {
            boxes.push(line.bounds);
        } else {
            line.mark(
                original_span(matched.text, matched.span.clone()),
                &mut boxes,
            );
        }
        Some(hit(matched.text, matched.span, boxes, true))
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

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn shared_matcher_preserves_native_line_coordinates() {
        let target = Target {
            id: "test".into(),
            revision: 9,
            open: None,
        };
        let line = |text: &str, y: f32, alternatives: Vec<String>| Line {
            text: text.into(),
            words: vec![],
            alternatives,
            bounds: [0.1, y, 0.3, 0.1],
            y,
        };
        let sheet = Sheet::new(
            3,
            [0; 32],
            vec![
                line("İstanbul records", 0.1, vec![]),
                line("project", 0.5, vec!["progress".into()]),
            ]
            .into(),
        );
        let exact = Query::new("records  PROJECT")
            .find(&target, &sheet)
            .unwrap();
        assert!(!exact.approximate);
        assert_eq!(exact.page, 3);
        assert_eq!(
            exact.boxes,
            vec![sheet.lines[0].bounds, sheet.lines[1].bounds]
        );
        assert_eq!(
            &exact.excerpt.text[exact.excerpt.emphasis],
            "records project"
        );
        for query in ["progress", "projext"] {
            let hit = Query::new(query).find(&target, &sheet).unwrap();
            assert!(hit.approximate);
            assert_eq!(hit.boxes, vec![sheet.lines[1].bounds]);
        }
    }
}
