use super::*;

#[test]
fn match_modes_and_unicode() {
    let text = normalize("İstanbul\n  BOOKS and café");
    let find = |q, m| Search::new(q, m).unwrap().find(&text, &[], 3);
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
    let find = |needle, text| Search::new(needle, "fuzzy").unwrap().find(text, &[], 3);
    for word in ["boocase", "bookxcase", "bookcaze"] {
        assert_eq!(find("bookcase", word).unwrap().kind, 3);
    }
    assert!(find("bookcase", "bookcsae").is_none());
    assert!(find("books", "boks").is_none());
    let q = Search::new("bookcase", "phrase").unwrap();
    assert!(q.find("bookcaze", &[], 3).is_none());
    assert_eq!(q.find("bookcaze", &["BOOKCASE".into()], 3).unwrap().kind, 2);
    assert_eq!(q.find("Bookcase", &["BOOKCASE".into()], 3).unwrap().kind, 1);
}

#[test]
fn clean_and_mixed_whitespace() {
    assert!(matches!(
        normalize("  first second  "),
        Cow::Borrowed("first second")
    ));
    let spaced = "one ".repeat(80);
    let dense = "one".repeat(80);
    for space in [" ", "\u{b}", "\n", "\t", "\r\n", "\u{2002}", "\u{3000}"] {
        for next in ["", " ", "\t", "\u{a0}", "\n "] {
            let separator = if matches!(space, "\n" | "\r\n") && next == "\n " {
                "\n"
            } else {
                " "
            };
            for (a, b) in [
                ("café", "Été 東京"),
                (spaced.as_str(), "two"),
                (dense.as_str(), "two"),
            ] {
                let raw = format!("{space}{a}{space}{next}{b}{next}{space}");
                assert_eq!(normalize(&raw), format!("{}{separator}{b}", a.trim_end()));
            }
        }
    }
}

#[test]
fn phrases_wrap_but_do_not_join_independent_sources() {
    let phrase = Search::new("amber green", "phrase").unwrap();
    let all = Search::new("green amber", "all").unwrap();
    for wrap in ["\n", "\r\n", "\r", " \r\n\t"] {
        let page = format!("Amber{wrap}green");
        assert_eq!(phrase.find(&page, &[], 3).unwrap().kind, 1);
    }
    for blank in ["\n\n", "\r\n\r\n", "\r\r", " \n \t\n", "\n\u{2002}\n\n"] {
        let page = format!("Amber{blank}green");
        assert!(phrase.find(&page, &[], 3).is_none());
        assert!(phrase.find("", std::slice::from_ref(&page), 3).is_none());
        let hit = all.find(&page, &[], 3).unwrap();
        assert_eq!(hit.kind, 1);
        assert_eq!(hit.excerpt.text, "Amber\ngreen");
        let next = format!("{page} and amber green");
        assert!(phrase.find(&next, &[], 3).is_some());
    }
}

#[test]
fn alternatives_preserve_term_order_and_literal_priority() {
    let a = ["late TERM".into(), "earlier\n  İSTANBUL café".into()];
    let q = Search::new("i\u{307}stanbul late café", "keyword").unwrap();
    let hit = q.find("diagram", &a, 3).unwrap();
    assert_eq!(hit.kind, 2);
    assert_eq!(&hit.excerpt.text[hit.excerpt.emphasis], "İSTANBUL");
    let literal = q.find("café", &a, 3).unwrap();
    assert_eq!(literal.kind, 1);
    assert_eq!(literal.excerpt.text, "café");
    let short = Search::new("nope x y z", "keyword").unwrap();
    assert_eq!(short.find("", &["y".into()], 3).unwrap().kind, 2);
    let q = Search::new("handwriting", "fuzzy").unwrap();
    let hit = q.find("東京 — handwritin!", &[], 3).unwrap();
    assert_eq!(&hit.excerpt.text[hit.excerpt.emphasis], "handwritin");
}

#[test]
fn alternatives_keep_their_own_text_and_word_boundaries() {
    let readings = [
        "Café İstanbul".to_owned(),
        "The\n Blue    Whale".to_owned(),
        "TIDE".to_owned(),
        "海流".to_owned(),
        "x".to_owned(),
    ];
    for (query, original) in [
        ("café i\u{307}stanbul", "Café İstanbul"),
        ("blue whale", "Blue Whale"),
        ("tide", "TIDE"),
        ("海流", "海流"),
        ("x", "x"),
    ] {
        let hit = Search::new(query, "phrase")
            .unwrap()
            .find("", &readings, 3)
            .unwrap();
        assert_eq!(hit.kind, 2);
        assert_eq!(&hit.excerpt.text[hit.excerpt.emphasis], original);
    }
    for query in ["whale tide", "tide海流", "xIDE"] {
        let search = Search::new(query, "phrase").unwrap();
        assert!(search.find("", &readings, 3).is_none());
    }
}

#[test]
fn all_excerpts_cover_near_distant_and_alternate_terms() {
    let q = Search::new("final first", "all").unwrap();
    let close = q.find("first and final", &[], 3).unwrap();
    assert_eq!(close.excerpt.text, "first and final");
    let apart = format!("First {} FINAL", "unrelated illustration ".repeat(100));
    let hit = q.find(&apart, &[], 3).unwrap();
    assert_eq!(hit.kind, 1);
    assert!(hit.excerpt.text.starts_with("First"));
    assert!(hit.excerpt.text.ends_with("FINAL"));
    assert!(hit.excerpt.text.contains(" … "));
    let q = Search::new("紙 first final", "all").unwrap();
    let hit = q.find(&apart, &["新聞紙".into()], 3).unwrap();
    assert_eq!(hit.kind, 2);
    assert!(hit.excerpt.text.contains("First"));
    assert!(hit.excerpt.text.contains("FINAL"));
    assert!(hit.excerpt.text.ends_with("新聞紙"));
    let words: Vec<_> = (0..16).map(|n| format!("言葉{n:02}")).collect();
    let q = Search::new(&words.join(" "), "all").unwrap();
    let text = words.join(&"文".repeat(100));
    let hit = q.find(&text, &[], 3).unwrap();
    assert!(hit.excerpt.text.len() <= 512);
    assert!(words.iter().all(|word| hit.excerpt.text.contains(word)));
}

fn frame(pages: &[(&[u8], &[&[u8]])], cursor: (u32, u32)) -> Vec<u8> {
    fn append(dst: &mut Vec<u8>, bytes: &[u8]) {
        dst.extend((bytes.len() as u32).to_be_bytes());
        dst.extend(bytes);
    }
    let mut input = Vec::new();
    append(&mut input, b"bookcase");
    append(&mut input, b"fuzzy");
    for n in [pages.len() as u32, 2, cursor.0, cursor.1] {
        input.extend(n.to_be_bytes());
    }
    for (text, alternatives) in pages {
        append(&mut input, text);
        input.extend((alternatives.len() as u32).to_be_bytes());
        for alt in *alternatives {
            append(&mut input, alt);
        }
    }
    input
}

#[test]
fn rank_cutoffs_drain_input_and_resume_weaker_pages() {
    let pages: &[(&[u8], &[&[u8]])] = &[
        (b"bookcaze", &[]),
        (b"bookcaze", &[]),
        (b"bookcaze", &[b"bookcase"]),
        (b"ink", &[b"bookcase"]),
        (b"bookcase", &[]),
        (b"bookcase", &[]),
        (b"bookcaze", &[]),
    ];
    for (cursor, want) in [
        ((0, 0), [(4, 1), (5, 1)]),
        ((1, 5), [(5, 1), (2, 2)]),
        ((2, 2), [(2, 2), (3, 2)]),
        ((2, 3), [(3, 2), (0, 3)]),
        ((3, 1), [(1, 3), (6, 3)]),
    ] {
        let input = frame(pages, cursor);
        let mut source = input.as_slice();
        let mut out = Vec::new();
        run(&mut source, &mut out).unwrap();
        assert!(source.is_empty());
        let mut raw = out.as_slice();
        for (page, kind) in want {
            assert_eq!(number(&mut raw).unwrap(), page);
            assert_eq!(raw[0], kind);
            raw = &raw[1..];
            let mut snippet = String::new();
            string(&mut raw, 4096, &mut snippet).unwrap();
            assert_eq!(snippet, if kind == 3 { "bookcaze" } else { "bookcase" });
        }
        assert!(raw.is_empty());
    }
    let malformed = frame(
        &[
            (b"bookcase", &[]),
            (b"bookcase", &[]),
            (b"ignored", &[b"\xff"]),
        ],
        (0, 0),
    );
    assert!(run(malformed.as_slice(), Vec::new()).is_err());
}

#[test]
fn excerpt_budget_preserves_long_unicode_matches() {
    for count in [167, 175] {
        let query = "稿".repeat(count);
        let text = format!("Long context before {query} and detailed text after");
        let hit = Search::new(&query, "phrase")
            .unwrap()
            .find(&text, &[], 3)
            .unwrap();
        let excerpt = reply_excerpt(hit.excerpt);
        assert!(excerpt.len() <= EXCERPT_LIMIT);
        if query.len() <= EXCERPT_LIMIT {
            assert!(excerpt.contains(&query));
        } else {
            assert!(excerpt.ends_with('…'));
            assert!(query.starts_with(excerpt.trim_end_matches('…')));
        }
    }
}

#[test]
fn shared_matcher_keeps_native_line_coordinates() {
    let q = Query::new("bookcase");
    let lines = [("İstanbul.", Vec::new()), ("東京 bookcaze.", Vec::new())];
    let iter = lines.iter().map(|(text, alt)| (*text, alt.as_slice()));
    let found = q.approximate(iter.clone(), true).unwrap();
    assert!(!found.alternative);
    assert_eq!(found.line, 1);
    assert_eq!(&found.text[found.span], "bookcaze");
    assert!(q.approximate(iter, false).is_none());
}
