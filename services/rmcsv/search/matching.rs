// The native reader and the hosted search worker use the same matching
// rules. Keep this module independent of UI, storage and recognition APIs.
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
            grams: keys(&text, fuzzy),
            text,
            fuzzy,
        }
    }

    pub fn matches<'a>(&'a self, folded: &'a str) -> impl Iterator<Item = Range<usize>> + 'a {
        folded
            .match_indices(self.text.as_str())
            .map(|(at, word)| at..at + word.len())
    }

    // The hosted worker has already folded this page for literal matching.
    // Walk word boundaries once, retaining offsets into that same string.
    pub fn fuzzy_span(&self, folded: &str) -> Option<Range<usize>> {
        if !self.fuzzy {
            return None;
        }
        let mut start = 0;
        for (end, c) in folded.char_indices().chain([(folded.len(), ' ')]) {
            if !c.is_alphanumeric() {
                if start < end && one_edit(&self.text, &folded[start..end]) {
                    return Some(start..end);
                }
                start = end + c.len_utf8();
            }
        }
        None
    }

    // Alternative OCR readings come before one-edit guesses. The line index
    // lets the desktop choose the original bounding box for its annotation.
    pub fn approximate<'a>(
        &self,
        lines: impl Iterator<Item = (&'a str, &'a [String])> + Clone,
        allow_fuzzy: bool,
    ) -> Option<Approximate<'a>> {
        for (line, (_, alternatives)) in lines.clone().enumerate() {
            for text in alternatives {
                if let Some(start) = text.to_lowercase().find(&self.text) {
                    return Some(Approximate {
                        line,
                        text,
                        span: start..start + self.text.len(),
                        alternative: true,
                    });
                }
            }
        }
        if allow_fuzzy && self.fuzzy {
            for (line, (text, _)) in lines.enumerate() {
                if let Some(span) = self.fuzzy_span(&text.to_lowercase()) {
                    return Some(Approximate {
                        line,
                        text,
                        span,
                        alternative: false,
                    });
                }
            }
        }
        None
    }
}

pub(super) struct Approximate<'a> {
    pub line: usize,
    pub text: &'a str,
    pub span: Range<usize>,
    pub alternative: bool,
}

pub(super) fn gram(bytes: &[u8]) -> u32 {
    let key = u32::from_be_bytes([0, bytes[0], bytes[1], bytes[2]]);
    key.wrapping_mul(0x9e37_79b1) & 0xffff_0000
}

fn keys(text: &str, fuzzy: bool) -> Vec<u32> {
    if !fuzzy {
        return text.as_bytes().windows(3).map(gram).collect();
    }
    // Space candidates by characters, even when a character spans multiple bytes.
    text.char_indices()
        .filter_map(|(i, _)| text.as_bytes()[i..].get(..3).map(gram))
        .collect()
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
