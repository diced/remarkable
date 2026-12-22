//! One query per process, over only the pages selected by the authorized
//! caller. Input and output use big-endian u32 lengths and UTF-8 strings.
#[allow(dead_code)] // Native highlights and posting lists use the other fields.
mod matching;

use matching::{Excerpt, Query};
use std::io::{self, ErrorKind::InvalidData, Read, Write};

struct Search {
    terms: Vec<Query>,
    all: bool,
    fuzzy: bool,
}

struct Hit {
    kind: u8,
    excerpt: Excerpt,
}

fn normalize(text: &str) -> String {
    text.split_whitespace().collect::<Vec<_>>().join(" ")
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
        Ok(Self {
            terms,
            all: mode == "all",
            fuzzy: mode == "fuzzy",
        })
    }

    fn find(&self, text: &str, alternatives: &[String]) -> Option<Hit> {
        let folded = text.to_lowercase();
        let mut best: Option<Hit> = None;
        for term in &self.terms {
            let hit = if let Some(span) = term.matches(&folded).next() {
                Hit {
                    kind: 1,
                    excerpt: Excerpt::new(text, span),
                }
            } else if let Some(m) =
                term.approximate(std::iter::once((text, alternatives)), self.fuzzy)
            {
                Hit {
                    kind: if m.alternative { 2 } else { 3 },
                    excerpt: Excerpt::new(m.text, m.span),
                }
            } else if self.all {
                return None;
            } else {
                continue;
            };
            // For an OR query prefer a literal match. For AND, flag the
            // entire hit if any required term used an alternate reading.
            if !self.all && hit.kind == 1 {
                return Some(hit);
            }
            if best.as_ref().is_none_or(|b| hit.kind > b.kind) {
                best = Some(hit);
            }
        }
        best
    }
}

fn number(input: &mut impl Read) -> io::Result<u32> {
    let mut bytes = [0; 4];
    input.read_exact(&mut bytes)?;
    Ok(u32::from_be_bytes(bytes))
}

fn string(input: &mut impl Read, limit: usize) -> io::Result<String> {
    let len = number(input)? as usize;
    if len > limit {
        return Err(InvalidData.into());
    }
    let mut data = vec![0; len];
    input.read_exact(&mut data)?;
    String::from_utf8(data).map_err(|_| InvalidData.into())
}

fn run(mut input: impl Read, mut output: impl Write) -> io::Result<()> {
    let search = Search::new(&string(&mut input, 1024)?, &string(&mut input, 16)?)?;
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
    for page in 0..count {
        let text = normalize(&string(&mut input, 1 << 20)?);
        let n = number(&mut input)?;
        if n > 4096 {
            return Err(InvalidData.into());
        }
        let mut alternatives = Vec::new();
        for _ in 0..n {
            alternatives.push(normalize(&string(&mut input, 1 << 20)?));
        }
        if let Some(hit) = search.find(&text, &alternatives) {
            let group = &mut ranked[hit.kind as usize - 1];
            if (u32::from(hit.kind), page) >= (first_kind, first_page) && group.len() < limit {
                group.push((page, hit.excerpt.text));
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
mod tests {
    use super::*;

    #[test]
    fn match_modes_and_unicode() {
        let text = normalize("İstanbul\n  BOOKS and café");
        let find = |q, m| Search::new(q, m).unwrap().find(&text, &[]);
        let hit = find("BOOKS and", "phrase").unwrap();
        assert_eq!(&hit.excerpt.text[hit.excerpt.emphasis], "BOOKS and");
        assert_eq!(find("café missing", "keyword").unwrap().kind, 1);
        assert!(find("café missing", "all").is_none());
        assert!(find("books café", "all").is_some());
        assert!(find("books café", "phrase").is_none());
        assert!(Search::new("    ", "phrase").is_err());
    }

    #[test]
    fn desktop_ocr_matching() {
        let find = |needle, text| Search::new(needle, "fuzzy").unwrap().find(text, &[]);
        for word in ["boocase", "bookxcase", "bookcaze"] {
            assert_eq!(find("bookcase", word).unwrap().kind, 3);
        }
        assert!(find("bookcase", "bookcsae").is_none());
        assert!(find("books", "boks").is_none());
        let q = Search::new("bookcase", "phrase").unwrap();
        assert!(q.find("bookcaze", &[]).is_none());
        assert_eq!(q.find("bookcaze", &["BOOKCASE".into()]).unwrap().kind, 2);
        assert_eq!(q.find("Bookcase", &["BOOKCASE".into()]).unwrap().kind, 1);
    }
}
