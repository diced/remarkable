//! Standard PDF ink and text annotations. Keep the same geometry and
//! per-document budget for the reader, raster exports and vector exports.
use super::backend::Dict;
use anyhow::{Context, Result, ensure};
use std::{cell::OnceCell, collections::BTreeMap, ffi::CStr, fmt::Write};

// Group names need not be unique. The catalog and annotations refer to
// the same dictionaries for the lifetime of this open source document.
pub(super) struct Reader<'a> {
    budget: usize,
    catalog: Option<Dict<'a>>,
    layers: OnceCell<Option<BTreeMap<usize, bool>>>,
}

impl<'a> Reader<'a> {
    pub fn new(catalog: Option<Dict<'a>>) -> Self {
        Self {
            budget: 32_768,
            catalog,
            layers: OnceCell::new(),
        }
    }

    fn defaults(&self) -> Option<BTreeMap<usize, bool>> {
        let properties = self.catalog.as_ref()?.dict(c"OCProperties")?;
        let config = properties.dict(c"D")?;
        if config.has(c"Intent") && config.name(c"Intent")? != b"View" {
            return None;
        }
        let base = if config.has(c"BaseState") {
            config.name(c"BaseState")?
        } else {
            b"ON"
        };
        let groups = |dict: &Dict<'a>, key: &CStr| -> Result<_> {
            let entries = if dict.has(key) {
                Some(dict.array(key).context("Invalid PDF layers")?)
            } else {
                None
            };
            let count = entries.as_ref().map_or(0, |a| a.len());
            ensure!(count <= 32_768, "Too many PDF layers");
            Ok((0..count).map(move |i| {
                let group = entries
                    .as_ref()
                    .and_then(|a| a.dict(i))
                    .context("Invalid layer")?;
                ensure!(group.name(c"Type") == Some(b"OCG"), "Invalid PDF layer");
                Ok(group.identity())
            }))
        };
        super::pdf::layer_defaults(
            base,
            groups(&properties, c"OCGs").ok()?,
            groups(&config, c"ON").ok()?,
            groups(&config, c"OFF").ok()?,
        )
        .ok()
    }

    fn visible(&self, item: &Dict<'_>) -> Option<bool> {
        if !item.has(c"OC") {
            return Some(true);
        }
        let group = item.dict(c"OC")?;
        // Membership expressions and usage-dependent rules require a
        // viewing context. Never flatten uncertain ink into the preview.
        if group.name(c"Type")? != b"OCG"
            || group.has(c"Usage")
            || (group.has(c"Intent") && group.name(c"Intent")? != b"View")
        {
            return None;
        }
        self.layers
            .get_or_init(|| self.defaults())
            .as_ref()?
            .get(&group.identity())
            .copied()
    }
}

#[derive(Default)]
pub(super) struct Markup {
    pub svg: String,
    pub incomplete: bool,
}

impl Markup {
    pub const WARNING: &'static str =
        "Some PDF annotations could not be included. Export Original PDF to keep them.";

    fn quad(path: &mut kurbo::BezPath, kind: &[u8], points: [f64; 8]) {
        use kurbo::Point;
        let [a, b, c, d] = std::array::from_fn(|i| Point::new(points[2 * i], points[2 * i + 1]));
        // Acrobat-style Z order starts at the top. Perimeter order
        // starts on the baseline. Keep rotated and skewed text aligned.
        let z_order = (b - a).dot(d - c) > 0.;
        let (c, d) = if z_order { (d, c) } else { (c, d) };
        if kind == b"Highlight" {
            path.move_to(a);
            for vertex in [b, c, d] {
                path.line_to(vertex);
            }
            path.close_path();
        } else {
            let (from, to) = match kind {
                b"StrikeOut" => (a.midpoint(d), b.midpoint(c)),
                _ if z_order => (d, c),
                _ => (a, b),
            };
            path.move_to(from);
            path.line_to(to);
        }
    }

    // InkList describes independent pen-down strokes in page coordinates.
    // Apply opacity once to the whole annotation, including overlapping strokes.
    fn ink(&mut self, item: &Dict<'_>, [r, g, b]: [u8; 3], alpha: f64, budget: &mut usize) -> bool {
        let width = if let Some(border) = item.dict(c"BS") {
            if border.name(c"S").is_some_and(|style| style != b"S") {
                return false;
            }
            border.number(c"W").unwrap_or(1.)
        } else if let Some(border) = item.array(c"Border") {
            if border.len() != 3 {
                return false;
            }
            let Some(width) = border.number(2) else {
                return false;
            };
            width
        } else {
            1.
        };
        if width == 0. {
            return true;
        }
        if !(0. ..=1_000_000.).contains(&width) {
            return false;
        }
        let Some(list) = item.array(c"InkList") else {
            return false;
        };
        let count = list.len();
        if !(1..=4096).contains(&count) || count > *budget {
            return false;
        }
        let mut path = String::new();
        let mut dots = String::new();
        for i in 0..count {
            let Some(stroke) = list.array(i) else {
                return false;
            };
            let n = stroke.len();
            // Share the document's markup allowance with QuadPoints. Each
            // unit pays for up to four vertices and at least one per stroke.
            if n == 0 || !n.is_multiple_of(2) || n > 32768 || n.div_ceil(8) > *budget {
                return false;
            }
            *budget -= n.div_ceil(8);
            let start = path.len();
            let mut previous = None;
            let mut line = false;
            for j in (0..n).step_by(2) {
                let Some(point) = coords(&stroke, j) else {
                    return false;
                };
                if previous == Some(point) {
                    continue;
                }
                line = previous.is_some();
                let command = if line { 'L' } else { 'M' };
                let _ = write!(path, "{command}{:.4} {:.4}", point[0], point[1]);
                previous = Some(point);
            }
            // A stationary tap needs an explicit dot. Zero-length paths
            // disappear in some consumers even with round caps.
            if !line && let Some([x, y]) = previous {
                path.truncate(start);
                let _ = write!(
                    dots,
                    r#"<circle cx="{x:.4}" cy="{y:.4}" r="{}"/>"#,
                    width / 2.
                );
            }
        }
        let _ = write!(
            self.svg,
            r##"<g opacity="{alpha}" fill="#{r:02x}{g:02x}{b:02x}">{dots}"##
        );
        if !path.is_empty() {
            let _ = write!(
                self.svg,
                r##"<path d="{path}" stroke="#{r:02x}{g:02x}{b:02x}" fill="none" stroke-width="{width}" stroke-linecap="round" stroke-linejoin="round"/>"##
            );
        }
        self.svg.push_str("</g>");
        true
    }

    pub fn read(dict: Dict<'_>, reader: &mut Reader<'_>) -> Markup {
        let mut out = Markup::default();
        let Some(list) = dict.array(c"Annots") else {
            return out;
        };
        let count = list.len();
        out.incomplete = count > 4096;
        for i in 0..count.min(4096) {
            let Some(item) = list.dict(i) else {
                continue;
            };
            let Some(kind) = item.name(c"Subtype") else {
                continue;
            };
            let flags = item.integer(c"F").unwrap_or(0);
            if flags & (2 | 32) != 0 || matches!(kind, b"Link" | b"Popup") {
                continue;
            }
            match reader.visible(&item) {
                Some(true) => {}
                Some(false) => continue,
                None => {
                    out.incomplete = true;
                    continue;
                }
            }
            let budget = &mut reader.budget;

            let alpha = item.number(c"CA").unwrap_or(1.);
            if !alpha.is_finite() {
                out.incomplete = true;
                continue;
            }
            let alpha = alpha.clamp(0., 1.);
            if alpha == 0. {
                continue;
            }
            let mut rgb = match kind {
                b"Ink" => [0., 0., 0.],
                b"Highlight" => [1., 1., 0.],
                b"Underline" | b"StrikeOut" => [1., 0., 0.],
                _ => {
                    out.incomplete = true;
                    continue;
                }
            };

            if let Some(color) = item.array(c"C") {
                let len = color.len();
                if kind == b"Ink" && len == 0 {
                    continue;
                }
                if !matches!(len, 1 | 3)
                    || !rgb.iter_mut().enumerate().all(|(j, v)| {
                        let Some(value) = color.number(j % len) else {
                            return false;
                        };
                        *v = value;
                        v.is_finite()
                    })
                {
                    out.incomplete = true;
                    if kind == b"Ink" {
                        continue;
                    }
                }
            }
            let [r, g, b] = rgb.map(|v| (v.clamp(0., 1.) * 255.).round() as u8);
            if kind == b"Ink" {
                if !out.ink(&item, [r, g, b], alpha, budget) {
                    out.incomplete = true;
                }
                continue;
            }

            let Some(quads) = item.array(c"QuadPoints") else {
                out.incomplete = true;
                continue;
            };
            let n = quads.len();
            if n == 0 || !n.is_multiple_of(8) || n > 32768 || n / 8 > *budget {
                out.incomplete = true;
                continue;
            }
            *budget -= n / 8;
            let mut path = kurbo::BezPath::new();
            for q in (0..n).step_by(8) {
                let Some(coords) = coords(&quads, q) else {
                    out.incomplete = true;
                    continue;
                };
                Self::quad(&mut path, kind, coords);
            }
            if path.is_empty() {
                continue;
            }
            let path = path.to_svg();
            let style = if kind == b"Highlight" {
                format!(r##"fill="#{r:02x}{g:02x}{b:02x}" style="mix-blend-mode:darken""##)
            } else {
                format!(r##"stroke="#{r:02x}{g:02x}{b:02x}" fill="none""##)
            };
            let _ = write!(out.svg, r#"<path d="{path}" {style} opacity="{alpha}"/>"#);
        }

        out
    }

    pub fn place(&mut self, height: f64, unit: f64, [a, b, c, d, x, y]: [f64; 6]) {
        self.svg = format!(
            r#"<g transform="translate(0 {height}) scale({unit} -{unit}) matrix({a} {b} {c} {d} {x} {y})">{}</g>"#,
            self.svg
        );
    }
}

fn coords<const N: usize>(array: &super::backend::Array<'_>, offset: usize) -> Option<[f64; N]> {
    let mut values = [0.; N];
    for (i, v) in values.iter_mut().enumerate() {
        *v = array.number(offset + i).filter(|n| n.abs() <= 1_000_000.)?;
    }
    Some(values)
}
