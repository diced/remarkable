//! One query per process, over only the pages selected by the authorized
//! caller. Input and output use big-endian u32 lengths and UTF-8 strings.
#[allow(dead_code)] // Native highlights and posting lists use the other fields.
mod matching;

use matching::{Excerpt, Query, gram};
use std::borrow::Cow;
use std::io::{self, ErrorKind::InvalidData, Read, Write};
use std::ops::Range;

struct Search {
    terms: Vec<Query>,
    all: bool,
    fuzzy: bool,
    prefixes: [u32; 256],
    short: u32,
}

struct Hit {
    kind: u8,
    excerpt: Excerpt,
}

// The Go adapter clips at 512 UTF-8 bytes. A prefix-only clip can discard
// the end of a long query even when the full match fits without context.
const EXCERPT_LIMIT: usize = 512;

fn reply_excerpt(excerpt: Excerpt) -> String {
    let Excerpt { text, emphasis } = excerpt;
    if text.len() <= EXCERPT_LIMIT {
        return text;
    }
    let matched = &text[emphasis.clone()];
    if matched.len() > EXCERPT_LIMIT {
        let end = matched.floor_char_boundary(EXCERPT_LIMIT - '…'.len_utf8());
        return format!("{}…", &matched[..end]);
    }
    let side = EXCERPT_LIMIT.saturating_sub(matched.len() + 2 * '…'.len_utf8()) / 2;
    if side == 0 {
        return matched.to_owned();
    }
    let start = text.ceil_char_boundary(emphasis.start.saturating_sub(side));
    let end = text.floor_char_boundary(emphasis.end + side);
    let head = if start > 0 { "…" } else { "" };
    let tail = if end < text.len() { "…" } else { "" };
    format!("{head}{}{tail}", &text[start..end])
}

// Borrow clean text. On a line break or repeated space, copy the unchanged
// runs into one string without allocating a table of all words on the page.
fn normalize(text: &str) -> Cow<'_, str> {
    let text = text.trim();
    // After trimming, an ASCII string can only need normalization at
    // repeated spaces, tabs or line separators.
    if text.is_ascii()
        && !text
            .as_bytes()
            .windows(2)
            .any(|w| matches!(w, [b' ', b' '] | [_, b'\t'..=b'\r']))
    {
        return Cow::Borrowed(text);
    }
    let mut last_space = false;
    let mut line_break = false;
    let mut from = 0;
    let mut out = String::new();
    for (i, c) in text.char_indices() {
        let space = c.is_whitespace();
        if !space {
            line_break = false;
        }
        if space && (last_space || c != ' ') {
            if from == 0 {
                out.reserve(text.len());
            }
            out.push_str(&text[from..i]);
            if !last_space {
                out.push(' ');
            }
            // A soft wrap still matches a space. A blank line separates
            // paragraphs or sources on a page and stops a phrase match.
            if c == '\r' || (c == '\n' && !text[..i].ends_with('\r')) {
                if line_break {
                    out.pop();
                    out.push('\n');
                }
                line_break = true;
            }
            from = i + c.len_utf8();
        }
        last_space = space;
    }
    if from == 0 {
        Cow::Borrowed(text)
    } else {
        out.push_str(&text[from..]);
        Cow::Owned(out)
    }
}

impl Search {
    fn new(query: &str, mode: &str) -> io::Result<Self> {
        let terms: Vec<Query> = match mode {
            "phrase" | "fuzzy" => vec![Query::new(query)],
            "keyword" | "all" => query.split_whitespace().map(Query::new).collect(),
            _ => return Err(InvalidData.into()),
        };
        if query.trim().is_empty() || terms.len() > 16 {
            return Err(InvalidData.into());
        }
        let mut prefixes = [0; 256];
        let mut short = 0;
        for (index, term) in terms.iter().enumerate() {
            if let Some(prefix) = term.grams.first() {
                prefixes[(prefix >> 24) as usize] |= 1 << index;
            } else {
                short |= 1 << index;
            }
        }
        Ok(Self {
            fuzzy: mode == "fuzzy" && terms[0].fuzzy,
            terms,
            all: mode == "all",
            prefixes,
            short,
        })
    }

    // Many pages contain hundreds of short OCR readings. Rule out terms whose
    // first three bytes cannot be present, then verify every candidate literally.
    // Hash collisions only result in an extra check.
    fn candidates(&self, folded: &str, pending: u32) -> u32 {
        if pending.count_ones() < 3 || folded.len() > 256 {
            return pending;
        }
        let mut possible = self.short;
        for bytes in folded.as_bytes().windows(3) {
            possible |= self.prefixes[(gram(bytes) >> 24) as usize];
        }
        possible & pending
    }

    fn find(&self, text: &str, alternatives: &[String], max_rank: u8) -> Option<Hit> {
        let text = normalize(text);
        let folded = text.to_lowercase();
        let mut pending = (1u32 << self.terms.len()) - 1;
        let mut matches: Vec<(usize, Range<usize>)> = Vec::new();
        for (index, term) in self.terms.iter().enumerate() {
            if let Some(span) = term.matches(&folded).next() {
                if !self.all {
                    return Some(Hit {
                        kind: 1,
                        excerpt: Excerpt::new(&text, span),
                    });
                }
                pending &= !(1 << index);
                matches.push((0, span));
            }
        }
        // Lowercase each alternative once, regardless of query length. For an
        // OR query only an earlier term can improve the current alternate hit.
        if pending != 0 && max_rank >= 2 {
            // A page can have thousands of short readings. Reuse a buffer
            // across them, preserving the original case for the excerpt.
            let mut candidate = String::new();
            for (index, alternative) in alternatives.iter().enumerate() {
                let text = normalize(alternative);
                if text.is_ascii() {
                    candidate.clear();
                    candidate.push_str(&text);
                    candidate.make_ascii_lowercase();
                } else {
                    candidate = text.to_lowercase();
                }
                let mut candidates = self.candidates(&candidate, pending);
                while candidates != 0 {
                    let term = candidates.trailing_zeros() as usize;
                    candidates &= candidates - 1;
                    if let Some(span) = self.terms[term].matches(&candidate).next() {
                        if !self.all {
                            pending = (1 << term) - 1;
                            matches.clear();
                            matches.push((index + 1, span));
                            break;
                        }
                        pending &= !(1 << term);
                        matches.push((index + 1, span));
                    }
                }
                if pending == 0 {
                    break;
                }
            }
        }
        if self.all && pending != 0 {
            return None;
        }
        if !matches.is_empty() {
            return Some(evidence(&text, alternatives, matches));
        }
        if self.fuzzy && max_rank >= 3 {
            let span = self.terms[0].fuzzy_span(&folded)?;
            return Some(Hit {
                kind: 3,
                excerpt: Excerpt::new(&text, span),
            });
        }
        None
    }
}

// Keep neighbouring terms in their original context. Distant terms and
// different OCR readings need an explicit break so they do not look adjacent.
fn evidence(text: &str, alternatives: &[String], mut spans: Vec<(usize, Range<usize>)>) -> Hit {
    // Keep enough room for every required term before assigning context.
    const BREAK: &str = " … ";
    let excerpt = |source: usize, span| {
        if source == 0 {
            Excerpt::new(text, span)
        } else {
            Excerpt::new(&normalize(&alternatives[source - 1]), span)
        }
    };
    let kind = if spans.iter().any(|(source, _)| *source != 0) {
        2
    } else {
        1
    };
    if spans.len() == 1 {
        let (source, span) = spans.pop().unwrap();
        return Hit {
            kind,
            excerpt: excerpt(source, span),
        };
    }
    spans.sort_unstable_by_key(|(source, span)| (*source, span.start));
    let first_end = spans[0].1.end;
    let required: usize = spans.iter().map(|(_, span)| span.len()).sum();
    let gap = (EXCERPT_LIMIT.saturating_sub(required) / (spans.len() - 1)).min(28);
    let mut groups: Vec<(usize, Range<usize>)> = Vec::new();
    for (source, span) in spans {
        if let Some((prior, last)) = groups.last_mut()
            && source == *prior
            && span.start <= last.end + gap
        {
            last.end = last.end.max(span.end);
        } else {
            groups.push((source, span));
        }
    }
    if groups.len() == 1 {
        let (source, span) = groups.pop().unwrap();
        let after = 62usize.saturating_sub(span.end - first_end);
        let mut excerpt = excerpt(source, span);
        // A long cluster already supplies context between its matched terms.
        if let Some((to, _)) = excerpt.text[excerpt.emphasis.end..]
            .char_indices()
            .nth(after)
        {
            excerpt.text.truncate(excerpt.emphasis.end + to);
            excerpt.text.push('…');
        }
        return Hit { kind, excerpt };
    }
    let snippets: Vec<_> = groups
        .into_iter()
        .map(|(source, span)| excerpt(source, span))
        .collect();
    let required: usize = snippets.iter().map(|s| s.emphasis.len()).sum();
    let spare = EXCERPT_LIMIT.saturating_sub(required + BREAK.len() * (snippets.len() - 1));
    let context = (spare / (2 * snippets.len())).min(14);
    let mut text = String::new();
    let mut emphasis = 0..0;
    for s in snippets {
        let from = s
            .text
            .ceil_char_boundary(s.emphasis.start.saturating_sub(context));
        let to = s.text.floor_char_boundary(s.emphasis.end + context);
        if text.is_empty() {
            emphasis = s.emphasis.start - from..s.emphasis.end - from;
        } else {
            text.push_str(BREAK);
        }
        text.push_str(&s.text[from..to]);
    }
    Hit {
        kind,
        excerpt: Excerpt { text, emphasis },
    }
}

fn number(input: &mut impl Read) -> io::Result<u32> {
    let mut bytes = [0; 4];
    input.read_exact(&mut bytes)?;
    Ok(u32::from_be_bytes(bytes))
}

fn string(input: &mut impl Read, limit: usize, target: &mut String) -> io::Result<()> {
    let len = number(input)? as usize;
    if len > limit {
        return Err(InvalidData.into());
    }
    let mut data = std::mem::take(target).into_bytes();
    // A large alternative can occupy a different slot on every page.
    if data.capacity() > (2 * len).max(256) {
        data = Vec::new();
    }
    data.resize(len, 0);
    input.read_exact(&mut data)?;
    *target = String::from_utf8(data).map_err(|_| InvalidData)?;
    Ok(())
}

fn run(mut input: impl Read, mut output: impl Write) -> io::Result<()> {
    let mut text = String::new();
    let mut scratch = String::new();
    string(&mut input, 1024, &mut text)?;
    string(&mut input, 16, &mut scratch)?;
    let search = Search::new(&text, &scratch)?;
    let count = number(&mut input)?;
    let limit = number(&mut input)? as usize;
    let first_kind = number(&mut input)?;
    let first_page = number(&mut input)?;
    if count > 20_000 || !(1..=51).contains(&limit) || first_kind > 3 || first_page > count {
        return Err(InvalidData.into());
    }
    // Retain just the first limit excerpts per rank. A literal hit at the
    // very end must still outrank a one-edit guess on the first page.
    let mut ranked: [Vec<(u32, String)>; 3] = Default::default();
    let mut alternatives = Vec::new();
    for page in 0..count {
        string(&mut input, 1 << 20, &mut text)?;
        let n = number(&mut input)?;
        if n > 4096 {
            return Err(InvalidData.into());
        }
        // Keep consuming and validating all input even if a page cannot
        // improve the result. The parent may still be writing to our pipe.
        let mut max_rank = if search.fuzzy { 3 } else { 2 };
        let mut kept = 0;
        for (rank, group) in ranked.iter().enumerate() {
            kept += group.len();
            if kept >= limit {
                max_rank = max_rank.min(rank as u8);
                break;
            }
        }
        let eligible = (u32::from(max_rank), page) >= (first_kind, first_page) && max_rank > 0;
        if eligible && max_rank >= 2 {
            alternatives.resize_with(n as usize, String::new);
            for alternative in &mut alternatives {
                string(&mut input, 1 << 20, alternative)?;
            }
        } else {
            for _ in 0..n {
                string(&mut input, 1 << 20, &mut scratch)?;
            }
        }
        if eligible && let Some(hit) = search.find(&text, &alternatives, max_rank) {
            let group = &mut ranked[hit.kind as usize - 1];
            if (u32::from(hit.kind), page) >= (first_kind, first_page) && group.len() < limit {
                group.push((page, reply_excerpt(hit.excerpt)));
            }
        }
    }
    // Return page ordinals, match kinds and excerpts in stable rank order.
    // The parent owns document IDs, titles and actual page numbers.
    let mut remaining = limit;
    for (rank, hits) in ranked.into_iter().enumerate() {
        for (page, excerpt) in hits.into_iter().take(remaining) {
            output.write_all(&page.to_be_bytes())?;
            output.write_all(&[(rank + 1) as u8])?;
            output.write_all(&(excerpt.len() as u32).to_be_bytes())?;
            output.write_all(excerpt.as_bytes())?;
            remaining -= 1;
        }
    }
    output.flush()
}

fn main() {
    let input = io::stdin().lock().take(33 << 20);
    if run(input, io::stdout().lock()).is_err() {
        std::process::exit(1);
    }
}

#[cfg(test)]
mod tests;
