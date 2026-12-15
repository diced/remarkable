//! Measured notebook text and the positions of ink attached to it.
use super::{escape, fonts};
use anyhow::{Context, Result, ensure};
use resvg::usvg::fontdb::{Family, Query, Style, Weight};
use rmapi::files::page::{
    InlineFormat, ParagraphStyle,
    blocks::{BlockBody, BlocksPage, CrdtId, Paragraph, SceneText},
};
use std::{collections::HashMap, fmt::Write};
use unicode_segmentation::UnicodeSegmentation;

#[derive(Default)]
pub(crate) struct Text {
    pub svg: String,
    pub bottom: Option<f64>,
    pub anchors: HashMap<CrdtId, (f64, f64)>,
}

#[derive(Clone, Copy, Default, PartialEq)]
struct Face {
    bold: bool,
    italic: bool,
}

// rmapi reports inline changes at scalar offsets. Use the same face for
// measuring and drawing, even when a style continues onto a wrapped line.
fn measure(p: &Paragraph, size: f64) -> (Vec<Face>, Vec<f64>) {
    if p.text.is_empty() {
        return Default::default();
    }
    let mut changes = p.formats.iter().peekable();
    let mut selected = Face::default();
    let mut styles = Vec::new();
    let mut widths = Vec::new();
    let mut used = Vec::new();
    for (i, c) in p.text.chars().enumerate() {
        while let Some(&(_, code)) = changes.next_if(|(at, _)| *at <= i) {
            match InlineFormat::from_code(code) {
                InlineFormat::BoldOn => selected.bold = true,
                InlineFormat::BoldOff => selected.bold = false,
                InlineFormat::ItalicOn => selected.italic = true,
                InlineFormat::ItalicOff => selected.italic = false,
                _ => {}
            }
        }
        let mut face = selected;
        face.bold |= p.style == Some(ParagraphStyle::Bold);
        if !used.contains(&face) {
            used.push(face);
        }
        styles.push(face);
        widths.push(if c as u32 >= 0x2e80 {
            size
        } else {
            0.55 * size
        });
    }
    let family = if p.style == Some(ParagraphStyle::Heading) {
        Family::Serif
    } else {
        Family::SansSerif
    };
    let db = fonts();
    // At most four font lookups, independent of the number of style changes.
    for variant in used {
        let Some(id) = db.query(&Query {
            families: &[family],
            weight: if variant.bold {
                Weight::BOLD
            } else {
                Weight::NORMAL
            },
            style: if variant.italic {
                Style::Italic
            } else {
                Style::Normal
            },
            ..Query::default()
        }) else {
            continue;
        };
        db.with_face_data(id, |data, index| {
            let Ok(face) = ttf_parser::Face::parse(data, index) else {
                return;
            };
            let scale = size / f64::from(face.units_per_em());
            for (i, c) in p.text.chars().enumerate() {
                if styles[i] == variant
                    && let Some(glyph) = face.glyph_index(c)
                    && let Some(advance) = face.glyph_hor_advance(glyph)
                {
                    widths[i] = f64::from(advance) * scale;
                }
            }
        });
    }
    (styles, widths)
}

fn write_spans(svg: &mut String, line: &str, styles: &[Face]) -> Result<()> {
    let mut previous = None;
    let mut start = 0;
    for ((at, _), &face) in line.char_indices().zip(styles) {
        if previous == Some(face) {
            continue;
        }
        if previous.is_some() {
            svg.push_str(&escape(&line[start..at]));
            svg.push_str("</tspan>");
        }
        write!(
            svg,
            r#"<tspan font-weight="{}" font-style="{}">"#,
            if face.bold { 700 } else { 400 },
            if face.italic { "italic" } else { "normal" }
        )?;
        start = at;
        previous = Some(face);
    }
    if previous.is_some() {
        svg.push_str(&escape(&line[start..]));
        svg.push_str("</tspan>");
    }
    Ok(())
}

// Ink can follow an arbitrary character when text wraps. rmapi exposes IDs
// for paragraph starts only. Resolve a text-only copy with markers in place
// of the requested characters so edits and tombstones use the same CRDT order.
fn character_anchors(page: &BlocksPage) -> Result<HashMap<(usize, usize), CrdtId>> {
    let mut markers = HashMap::new();
    for block in &page.blocks {
        if let BlockBody::TreeNode(node) = &block.body
            && let Some(a) = &node.anchor
            && a.id.value.author != 0
        {
            let index = markers.len() as u32;
            let marker = char::from_u32(0x10000 + index).context("Too many text anchors")?;
            markers.entry(a.id.value).or_insert(marker);
        }
    }
    let mut result = HashMap::new();
    if markers.is_empty() {
        return Ok(result);
    }
    let mut copy = BlocksPage::new(Vec::new());
    for block in &page.blocks {
        if !matches!(block.body, BlockBody::RootText(_)) {
            continue;
        }
        let mut block = block.clone();
        let BlockBody::RootText(text) = &mut block.body else {
            continue;
        };
        for item in &mut text.items {
            let Some(run) = &mut item.value else { continue };
            let start = item.item_id;
            run.text.text = run
                .text
                .text
                .chars()
                .enumerate()
                .map(|(i, c)| {
                    if c == '\n' {
                        return c;
                    }
                    let id = CrdtId::new(start.author, start.counter.saturating_add(i as u64));
                    markers.get(&id).copied().unwrap_or(' ')
                })
                .collect()
        }
        copy.blocks.push(block);
    }
    let ids: HashMap<_, _> = markers
        .into_iter()
        .map(|(id, marker)| (marker, id))
        .collect();
    if let Some(text) = copy.resolve()?.text {
        for (row, p) in text.paragraphs.iter().enumerate() {
            for (column, ch) in p.text.chars().enumerate() {
                if let Some(&id) = ids.get(&ch) {
                    result.insert((row, column), id);
                }
            }
        }
    }
    Ok(result)
}

// Return complete lines with their original whitespace. Offsets into the
// text and inline formats count Unicode scalar values, not UTF-8 bytes.
fn wrap<'a>(text: &'a str, columns: &[f64], width: f64) -> Vec<&'a str> {
    let mut lines = Vec::new();
    let (mut start, mut end, mut at) = (0, 0, 0);
    let mut used = 0.;
    for token in text.split_inclusive(char::is_whitespace) {
        let word = token.trim_end();
        let count = word.chars().count();
        let advance: f64 = columns[at..at + count].iter().sum();
        let mut place = |part: &str, size: f64| {
            if used > 0. && size > 0. && used + size > width {
                lines.push(&text[start..end]);
                start = end;
                used = 0.;
            }
            used += size;
            end += part.len();
        };
        if advance <= width {
            place(word, advance);
            at += count;
        } else {
            // A long link or an unspaced script can span multiple lines.
            // Keep combining marks and emoji sequences with their base.
            for cluster in word.graphemes(true) {
                let next = at + cluster.chars().count();
                place(cluster, columns[at..next].iter().sum());
                at = next;
            }
        }
        if token.len() > word.len() {
            end += token.len() - word.len();
            used += columns[at];
            at += 1;
            if token.ends_with(['\u{2028}', '\u{2029}', '\n']) {
                lines.push(&text[start..end]);
                start = end;
                used = 0.;
            }
        }
    }
    if start < end {
        lines.push(&text[start..end]);
    }
    lines
}

pub(crate) fn layout(typed: Option<&SceneText>, page: &BlocksPage, draw: bool) -> Result<Text> {
    let mut out = Text::default();
    let Some(t) = typed else { return Ok(out) };
    let visible = t.paragraphs.iter().any(|p| {
        !p.text.trim().is_empty()
            || matches!(
                p.style,
                Some(ParagraphStyle::Checkbox | ParagraphStyle::CheckboxChecked)
            )
    });
    let draw = draw && visible;
    if !visible
        && !page
            .blocks
            .iter()
            .any(|block| matches!(&block.body, BlockBody::TreeNode(node) if node.anchor.is_some()))
    {
        return Ok(out);
    }
    ensure!(
        t.x.is_finite() && t.y.is_finite() && t.width.is_finite(),
        "Invalid notebook text box"
    );
    let characters = character_anchors(page)?;
    let mut baseline = t.y;
    let mut descent = 0.;
    let mut last = (t.x, t.y);
    let mut ordinal = 0;
    for (i, p) in t.paragraphs.iter().enumerate() {
        let style = p.style.unwrap_or(ParagraphStyle::Basic);
        let heading = style == ParagraphStyle::Heading;
        let bold = style == ParagraphStyle::Bold;
        let (size, line_height, family) = if heading {
            (64., 76., "serif")
        } else if bold {
            (36., 43., "sans-serif")
        } else {
            (32., 45.55, "sans-serif")
        };
        let (indent, symbol) = match style {
            ParagraphStyle::Bullet => (48., "•".into()),
            ParagraphStyle::Bullet2 => (96., "•".into()),
            ParagraphStyle::Checkbox => (48., "☐".into()),
            ParagraphStyle::CheckboxChecked => (48., "☑".into()),
            _ if style.code() == 8 => {
                ordinal += 1;
                (48., format!("{ordinal}."))
            }
            _ => (0., String::new()),
        };
        if style.code() != 8 {
            ordinal = 0
        }
        let x = t.x + 4. + indent;
        baseline += if i == 0 {
            4. + 0.925 * size
        } else {
            descent
                + 24.
                + if heading {
                    64.
                } else if bold {
                    16.
                } else {
                    0.
                }
                + 0.925 * size
        };
        descent = line_height - 0.925 * size;
        out.anchors.insert(p.start, (x, baseline));
        if i == 0 {
            out.anchors
                .insert(CrdtId::new(0, (1 << 48) - 2), (x, baseline));
        }
        if draw && !symbol.is_empty() {
            write!(
                out.svg,
                r#"<text x="{}" y="{baseline}" text-anchor="end" font-family="sans-serif" font-size="{size}">{symbol}</text>"#,
                x - 12.
            )?;
        }
        let (styles, columns) = measure(p, size);
        let max_width = (t.width as f64 - indent - 8.).max(32.);
        let mut xpos = x;
        let mut offset = 0;
        let decoration = if style == ParagraphStyle::CheckboxChecked {
            r#" text-decoration="line-through""#
        } else {
            ""
        };
        for (index, row) in wrap(&p.text, &columns, max_width).into_iter().enumerate() {
            if index > 0 {
                baseline += line_height;
            }
            let line = row.trim_end_matches(['\u{2028}', '\u{2029}', '\n']);
            if draw && !line.is_empty() {
                write!(
                    out.svg,
                    r#"<text x="{x}" y="{baseline}" xml:space="preserve" font-family="{family}" font-size="{size}"{decoration}>"#
                )?;
                write_spans(&mut out.svg, line, &styles[offset..])?;
                out.svg.push_str("</text>");
                ensure!(out.svg.len() <= 8 << 20, "Oversized typed text");
            }
            xpos = x;
            for ch in row.chars() {
                if let Some(&id) = characters.get(&(i, offset)) {
                    out.anchors.insert(id, (xpos, baseline));
                }
                if !matches!(ch, '\u{2028}' | '\u{2029}' | '\n') {
                    xpos += columns[offset];
                }
                offset += 1;
            }
        }
        // A trailing newline leaves an empty paragraph for the cursor.
        // End-anchored marks still follow the last populated line.
        if i == 0 || i + 1 < t.paragraphs.len() || !p.text.is_empty() {
            last = (xpos, baseline);
        }
    }
    out.anchors.insert(CrdtId::new(0, (1 << 48) - 1), last);
    out.bottom = visible.then_some(baseline + descent + 24.);
    Ok(out)
}
