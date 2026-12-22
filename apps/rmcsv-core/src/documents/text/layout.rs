//! Capture word rectangles during PDF text extraction. Unsupported fonts or
//! operators fall back to lopdf's text-only reader without guessed positions.
use super::{PAGE_TEXT_BYTES, PDF_CONTENT_BYTES, base_fonts, numbers};
use anyhow::{Context, Result, bail, ensure};
use kurbo::{Affine, Point, Rect};
use lopdf::{Dictionary, Document as Pdf, Encoding, Object, ObjectId, content::Content};
use std::cell::LazyCell;

struct Font<'a> {
    decoder: Encoding<'a>,
    widths: Vec<f64>,
    default: f64,
    step: usize,
    ascent: f64,
    descent: f64,
}

impl<'a> Font<'a> {
    fn load(pdf: &'a Pdf, font: &'a Dictionary) -> Result<Self> {
        #[cfg(test)]
        super::tests::FONT_LOADS.set(super::tests::FONT_LOADS.get() + 1);
        let decoder = font.get_font_encoding_with_limit(pdf, PDF_CONTENT_BYTES)?;
        let mut widths = vec![];
        let mut default = 0.;
        let mut step = 1;
        let mut base = font;
        if font.get(b"Subtype")?.as_name()? == b"Type0" {
            ensure!(
                font.get_deref(b"Encoding", pdf)?.as_name()? == b"Identity-H",
                "Unsupported CMap"
            );
            step = 2;
            let descendant = font
                .get_deref(b"DescendantFonts", pdf)?
                .as_array()?
                .first()
                .context("No descendant")?;
            base = pdf.dereference(descendant)?.1.as_dict()?;
            default = base
                .get_deref(b"DW", pdf)
                .and_then(Object::as_float_f64)
                .unwrap_or(1000.);
            if let Ok(table) = base.get_deref(b"W", pdf) {
                // A W entry is either first [w1 w2 ...] or first last width.
                let mut entries = table.as_array()?.iter();
                while let Some(first) = entries.next() {
                    let start = u16::try_from(first.as_i64()?)? as usize;
                    ensure!(start >= widths.len(), "Unordered font metrics");
                    widths.resize(start, default);
                    let range = pdf
                        .dereference(entries.next().context("Missing width range")?)?
                        .1;
                    if let Object::Array(list) = range {
                        ensure!(start + list.len() <= 65536, "Invalid widths");
                        for width in list {
                            widths.push(width.as_float_f64()?);
                        }
                    } else {
                        let last = u16::try_from(range.as_i64()?)? as usize;
                        ensure!(last >= start, "Invalid width range");
                        widths.resize(
                            last + 1,
                            entries.next().context("Missing width")?.as_float_f64()?,
                        );
                    }
                }
            }
        } else if let Ok(table) = font.get_deref(b"Widths", pdf) {
            ensure!(
                font.get(b"Subtype")?.as_name()? != b"Type3",
                "Custom glyph matrix"
            );
            let first = u8::try_from(font.get(b"FirstChar")?.as_i64()?)? as usize;
            let list = table.as_array()?;
            ensure!(first + list.len() <= 256, "Invalid widths");
            widths.resize(first, 0.);
            for width in list {
                widths.push(width.as_float_f64()?);
            }
        } else {
            let metrics =
                base_fonts::advances(font.get(b"BaseFont")?.as_name()?).context("No widths")?;
            widths.resize(32, 0.);
            widths.extend(metrics.iter().copied().map(f64::from));
        }
        let descriptor = base
            .get_deref(b"FontDescriptor", pdf)
            .and_then(Object::as_dict)
            .ok();
        let metric = |key: &[u8], fallback| {
            descriptor
                .and_then(|d| d.get_deref(key, pdf).ok()?.as_float_f64().ok())
                .unwrap_or(fallback)
                / 1000.
        };
        Ok(Self {
            decoder,
            widths,
            default,
            step,
            ascent: metric(b"Ascent", 800.).clamp(0.65, 1.25),
            descent: metric(b"Descent", -200.).clamp(-0.45, -0.1),
        })
    }
}

#[derive(Default)]
struct Words {
    text: String,
    boxes: Vec<Rect>,
    cursor: Option<Point>,
}

impl Words {
    fn line(&mut self) {
        self.cursor = None;
    }

    fn show(&mut self, state: &State, pen: &mut Affine, bytes: &[u8]) -> Result<()> {
        let font = state.font.context("No text font")?;
        ensure!(
            bytes.len().is_multiple_of(font.step),
            "Invalid character code"
        );
        let transform =
            state.ctm * *pen * Affine::scale_non_uniform(state.size * state.scale, state.size);
        ensure!(
            transform.is_finite() && transform.determinant().abs() > 1e-10,
            "Invalid text transform"
        );
        // PDF writers often position each glyph separately. Keep kerning
        // inside words and treat a jump to the next word or line as a space.
        if let Some(last) = self.cursor {
            let p = transform.inverse() * last;
            if p.x.abs() > 0.16 || p.y.abs() > 0.3 {
                self.line();
            }
        }
        let mut joined = self.cursor.is_some();
        let mut decoded = String::new();
        let mut x = 0.;
        let baseline = state.rise / state.size;
        for code in bytes.chunks_exact(font.step) {
            let glyph = match code {
                [byte] => *byte as usize,
                [a, b] => u16::from_be_bytes([*a, *b]) as usize,
                _ => unreachable!(),
            };
            let width = font.widths.get(glyph).copied().unwrap_or(font.default) / 1000.;
            decoded.clear();
            font.decoder.write_to_string(code, &mut decoded)?;
            let rect = transform.transform_rect_bbox(Rect::new(
                x,
                baseline + font.descent,
                x + width,
                baseline + font.ascent,
            ));
            ensure!(rect.is_finite(), "Invalid text bounds");
            for c in decoded.chars() {
                if c.is_whitespace() {
                    joined = false;
                    continue;
                }
                if !joined {
                    ensure!(self.boxes.len() < 32768, "Word position limit");
                    if !self.text.is_empty() {
                        self.text.push(' ');
                    }
                    self.boxes.push(rect);
                } else if let Some(prev) = self.boxes.last_mut() {
                    *prev = prev.union(rect);
                }
                self.text.push(c);
                ensure!(self.text.len() <= PAGE_TEXT_BYTES, "Page text truncated");
                joined = true;
            }
            let gap = state.tracking + if code == [32] { state.spacing } else { 0. };
            x += width + gap / state.size;
        }
        *pen *= Affine::translate((x * state.size * state.scale, 0.));
        self.cursor = joined.then(|| state.ctm * *pen * Point::ORIGIN);
        Ok(())
    }
}

#[derive(Clone, Copy, Default)]
struct State<'a> {
    ctm: Affine,
    font: Option<&'a Font<'a>>,
    size: f64,
    scale: f64,
    leading: f64,
    rise: f64,
    tracking: f64,
    spacing: f64,
}

pub(super) fn read(
    pdf: &Pdf,
    page: ObjectId,
    content: &[u8],
    bounds: Rect,
    placement: Affine,
    text: &mut String,
    boxes: &mut Vec<[f32; 4]>,
) -> Result<()> {
    let fonts = pdf.get_page_fonts(page)?;
    ensure!(fonts.len() <= 64, "Too many fonts");
    // A shared resource dictionary can list every font in the book. Decode
    // each mapping at most once on this page, only when a Tf selects it.
    let fonts: std::collections::BTreeMap<_, _> = fonts
        .into_iter()
        .map(|(name, dict)| (name, LazyCell::new(move || Font::load(pdf, dict).ok())))
        .collect();
    let mut state = State {
        scale: 1.,
        ..State::default()
    };
    let mut saved = Vec::new();
    let mut line = Affine::IDENTITY;
    let mut pen = line;
    let mut words = Words::default();
    for op in Content::decode_iter(content) {
        let op = op?;
        let args = op.operands.as_slice();
        let arg =
            |i: usize| -> Result<_> { Ok(args.get(i).context("Missing operand")?.as_float_f64()?) };
        match op.operator.as_str() {
            "q" => {
                ensure!(saved.len() < 256, "Nested PDF state");
                saved.push(state);
            }
            "Q" => state = saved.pop().context("Missing PDF state")?,
            "cm" => state.ctm *= Affine::new(numbers(args)?),
            "BT" => {
                line = Affine::IDENTITY;
                pen = line;
            }
            "ET" => words.line(),
            "Tf" => {
                state.font = fonts
                    .get(args.first().context("Missing font")?.as_name()?)
                    .and_then(|font| font.as_ref());
                state.size = arg(1)?;
            }
            "Tc" => state.tracking = arg(0)?,
            "Tw" => state.spacing = arg(0)?,
            "Ts" => state.rise = arg(0)?,
            "Tz" => state.scale = arg(0)? / 100.,
            "TL" => state.leading = arg(0)?,
            "Tm" => {
                line = Affine::new(numbers(args)?);
                pen = line;
            }
            "Td" | "TD" => {
                let [x, y] = numbers(args)?;
                if op.operator == "TD" {
                    state.leading = -y;
                }
                line *= Affine::translate((x, y));
                pen = line;
            }
            "T*" | "'" | "\"" => {
                if op.operator == "\"" {
                    state.spacing = arg(0)?;
                    state.tracking = arg(1)?;
                }
                line *= Affine::translate((0., -state.leading));
                pen = line;
                words.line();
                if op.operator != "T*" {
                    words.show(
                        &state,
                        &mut pen,
                        args.last().context("Missing string")?.as_str()?,
                    )?;
                }
            }
            "Tj" => words.show(
                &state,
                &mut pen,
                args.first().context("Missing string")?.as_str()?,
            )?,
            "TJ" => {
                for item in args.first().context("Missing array")?.as_array()? {
                    if let Object::String(bytes, _) = item {
                        words.show(&state, &mut pen, bytes)?;
                    } else {
                        let adjust = item.as_float_f64()? / 1000.;
                        pen *= Affine::translate((-adjust * state.size * state.scale, 0.));
                        if adjust < -0.1 {
                            words.line();
                        }
                    }
                }
            }
            _ => {}
        }
    }
    if !placement.is_finite() {
        bail!("Invalid PDF placement");
    }
    let sheet = Rect::new(0., 0., 1., 1.);
    let mut gap = false;
    for (word, rect) in words.text.split(' ').zip(words.boxes) {
        // An extended notebook sheet can show paper beyond the PDF or form.
        // Keep partially visible words and words with missing metrics.
        if rect.width() > 0. && rect.height() > 0. && !bounds.overlaps(rect) {
            gap = !text.is_empty();
            continue;
        }
        if gap {
            // A double space separates visible runs. No query can contain
            // that gap after whitespace normalization, even a punctuation query.
            text.push(' ');
            gap = false;
        }
        if !text.is_empty() {
            text.push(' ');
        }
        text.push_str(word);
        let r = placement
            .transform_rect_bbox(rect.intersect(bounds))
            .intersect(sheet);
        if !r.is_finite() || r.width() <= 0. || r.height() <= 0. {
            boxes.push([0.; 4]);
        } else {
            boxes.push([r.x0, r.y0, r.width(), r.height()].map(|n| n as f32));
        }
    }
    Ok(())
}
