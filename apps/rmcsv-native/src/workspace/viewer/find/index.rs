//! Only lives while Find is open. Page scans and matching run on a worker.
use crate::documents::Document;
use crate::handwriting::Excerpt;
use tokio_util::sync::CancellationToken;
use unicode_normalization::UnicodeNormalization;

const INDEX_BYTES: usize = 16 << 20;
const POSITION_BYTES: usize = 12 << 20;
const PAGE_BOX_LIMIT: usize = 128;

pub(super) struct Index {
    pages: Vec<PageText>,
    warning: Option<String>,
}

struct PageText {
    page: usize,
    original: Box<str>,
    folded: Option<Box<str>>,
    words: Box<[Word]>,
}

// Offsets refer to the lowercase, space-normalized string. Storing just an
// end offset and four fractions costs 12 bytes per word, independent of DPI.
struct Word {
    end: u32,
    bounds: [u16; 4],
}

impl Word {
    fn collect(text: &str, boxes: &[[f32; 4]], budget: &mut usize) -> Box<[Self]> {
        let mut end = 0;
        let words: Box<_> = text
            .split(' ')
            .filter_map(|word| {
                end += word.len() as u32 + 1;
                (!word.is_empty()).then_some(end - 1)
            })
            .zip(boxes)
            .take(*budget)
            .map(|(end, bounds)| Self {
                end,
                bounds: bounds.map(|n| (n * u16::MAX as f32).round() as u16),
            })
            .collect();
        *budget -= words.len();
        words
    }
}

impl PageText {
    fn boxes(&self, starts: impl Iterator<Item = usize>, len: usize) -> Vec<[f32; 4]> {
        let mut boxes: Vec<[f32; 4]> = vec![];
        if self.words.is_empty() {
            return boxes;
        }
        let mut next = 0;
        for start in starts {
            let first = self
                .words
                .partition_point(|word| word.end as usize <= start);
            if first == self.words.len() {
                break;
            }
            let mut previous = None;
            for i in first.max(next)..self.words.len() {
                if i > 0 && self.words[i - 1].end as usize + 1 >= start + len {
                    break;
                }
                next = i + 1;
                let [x, y, w, h] = self.words[i].bounds.map(|v| v as f32 / u16::MAX as f32);
                if w == 0. || h == 0. {
                    continue;
                }
                // Join words in a phrase on the same line, keeping separate
                // boxes for wrapped matches and repeated occurrences.
                if let Some(j) = previous {
                    let [left, top, width, height]: [f32; 4] = boxes[j];
                    if (y - top).abs() < h.min(height) * 0.45
                        && x >= left
                        && x <= left + width + h.max(height)
                    {
                        let bottom = (top + height).max(y + h);
                        let right = (left + width).max(x + w);
                        boxes[j] = [left, top.min(y), right - left, bottom - top.min(y)];
                        continue;
                    }
                }
                previous = Some(boxes.len());
                boxes.push([x, y, w, h]);
                if boxes.len() == PAGE_BOX_LIMIT {
                    return boxes;
                }
            }
        }
        boxes
    }
}

pub(super) struct Hit {
    pub page: usize,
    pub excerpt: Excerpt,
    pub boxes: Vec<[f32; 4]>,
}

pub(super) struct Results {
    pub hits: Vec<Hit>,
    pub warning: Option<String>,
    pub has_text: bool,
}

pub(super) fn normalize(text: &str) -> String {
    let mut joined = String::with_capacity(text.len());
    for word in text.split_whitespace() {
        if !joined.is_empty() {
            joined.push(' ');
        }
        if word.is_ascii() {
            joined.push_str(word);
        } else {
            joined.extend(word.nfc());
        }
    }
    joined
}

fn normalize_page(text: &str, positioned: bool) -> String {
    if !positioned {
        return normalize(text);
    }
    // The PDF layout has already normalized whitespace. Preserve the double
    // spaces where it omitted words, but normalize appended notes as usual.
    let (pdf, notes) = text.split_once('\n').unwrap_or((text, ""));
    let mut joined = if pdf.is_ascii() {
        pdf.to_owned()
    } else {
        pdf.nfc().collect()
    };
    if !notes.is_empty() {
        joined.push(' ');
        joined.push_str(&normalize(notes));
    }
    joined
}

impl Index {
    pub fn build(doc: &Document, stop: &CancellationToken) -> Self {
        let mut pages = Vec::new();
        let mut left = INDEX_BYTES;
        let mut positions = POSITION_BYTES / size_of::<Word>();
        let mut cutoff = None;
        let complete = doc
            .visit_page_text_with_boxes(
                || {
                    anyhow::ensure!(!stop.is_cancelled(), "Find closed");
                    Ok(())
                },
                |page, text, boxes| {
                    let text = normalize_page(text, !boxes.is_empty());
                    let folded = text.to_lowercase();
                    let words = Word::collect(&folded, boxes, &mut positions);
                    let folded = (folded != text).then(|| folded.into_boxed_str());
                    let bytes = text.len() + folded.as_deref().map_or(0, str::len);
                    if bytes > left {
                        cutoff = Some(page);
                        anyhow::bail!("Text index full");
                    }
                    left -= bytes;
                    pages.push(PageText {
                        page,
                        original: text.into_boxed_str(),
                        folded,
                        words,
                    });
                    Ok(())
                },
            )
            .unwrap_or(false);
        let warning = match cutoff {
            Some(n) => Some(format!("Search stopped before page {}.", n + 1)),
            None if !complete => Some("Some text couldn’t be read.".into()),
            None => None,
        };
        Self { pages, warning }
    }

    pub fn search(&self, query: &str, cancelled: impl Fn() -> bool) -> Results {
        let mut hits = vec![];
        for entry in &self.pages {
            if cancelled() {
                break;
            }
            let text = &*entry.original;
            let folded = entry.folded.as_deref().unwrap_or(text);
            let mut starts = folded.match_indices(query).map(|(start, _)| start);
            if let Some(start) = starts.next() {
                hits.push(Hit {
                    page: entry.page,
                    excerpt: Excerpt::new(text, start..start + query.len()),
                    boxes: entry.boxes(std::iter::once(start).chain(starts), query.len()),
                });
            }
        }
        Results {
            hits,
            warning: self.warning.clone(),
            has_text: !self.pages.is_empty(),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn omitted_pdf_words_break_phrases_without_adding_searchable_punctuation() {
        let text = normalize_page("first  last\ntyped  note", true);
        let boxes = [[0.1; 4], [0.3; 4]];
        let words = Word::collect(&text, &boxes, &mut boxes.len());
        let index = Index {
            pages: vec![PageText {
                page: 0,
                original: text.into(),
                folded: None,
                words,
            }],
            warning: None,
        };
        let search = |query| index.search(&normalize(query), || false).hits;
        for query in ["|", "first last", "first  last"] {
            assert!(search(query).is_empty());
        }
        let last = search("last");
        assert_eq!(last.len(), 1);
        assert_eq!(last[0].boxes.len(), 1);
        assert!((last[0].boxes[0][0] - 0.3).abs() < 0.001);
        assert_eq!(search("typed note").len(), 1);
    }
}
