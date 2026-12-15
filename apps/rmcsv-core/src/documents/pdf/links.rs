//! Resolve links only after every sheet is placed. Copying source annotations
//! directly can retain the entire input PDF via an omitted destination's Parent.
use super::{pdf_rect, rect};
use anyhow::Result;
use kurbo::{Affine, Rect};
use lopdf::{Dictionary, Document as Pdf, Object, ObjectId, dictionary};
use std::collections::{HashMap, HashSet};

struct Placement {
    origin: *const super::Document,
    output: ObjectId,
    matrix: Affine,
    visible: Rect,
}

#[derive(Clone, Copy)]
enum View {
    Fit,
    Point {
        x: Option<f64>,
        y: Option<f64>,
        zoom: Option<f64>,
    },
    FitH(Option<f64>),
    FitV(Option<f64>),
    Region(Rect),
}

type Destination = (ObjectId, View);

fn destination(pdf: &Pdf, value: &Object) -> Option<Destination> {
    let mut v = pdf.dereference(value).ok()?.1;
    if let Object::Dictionary(dict) = v {
        v = dict.get_deref(b"D", pdf).ok()?;
    }
    let array = v.as_array().ok()?;
    let id = array.first()?.as_reference().ok()?;
    let item = |i| Some(pdf.dereference(array.get(i)?).ok()?.1);
    let number = |i| item(i)?.as_float_f64().ok().filter(|v| v.is_finite());
    let view = match item(1)?.as_name().ok()? {
        b"XYZ" => View::Point {
            x: number(2),
            y: number(3),
            zoom: number(4),
        },
        b"FitH" | b"FitBH" => View::FitH(number(2)),
        b"FitV" | b"FitBV" => View::FitV(number(2)),
        b"FitR" => View::Region(Rect::new(number(2)?, number(3)?, number(4)?, number(5)?).abs()),
        _ => View::Fit,
    };
    Some((id, view))
}

impl View {
    // Source transforms only include translation, scale and quarter turns.
    // A null coordinate in a PDF destination must stay unrestricted.
    fn placed(self, matrix: Affine) -> Self {
        let [a, b, c, d, e, f] = matrix.as_coeffs();
        match self {
            Self::Fit => Self::Fit,
            Self::Region(r) => Self::Region(matrix.transform_rect_bbox(r)),
            Self::FitH(y) if a == 0. => Self::FitV(y.map(|v| c * v + e)),
            Self::FitV(x) if a == 0. => Self::FitH(x.map(|v| b * v + f)),
            Self::FitH(y) => Self::FitH(y.map(|v| d * v + f)),
            Self::FitV(x) => Self::FitV(x.map(|v| a * v + e)),
            Self::Point { x, y, zoom } => {
                let (x, y) = if a == 0. {
                    (y.map(|v| c * v + e), x.map(|v| b * v + f))
                } else {
                    (x.map(|v| a * v + e), y.map(|v| d * v + f))
                };
                Self::Point { x, y, zoom }
            }
        }
    }

    // When a spread is split, prefer the half containing the destination.
    fn distance(self, crop: Rect) -> f64 {
        let (x, y) = match self {
            Self::Fit => return 0.,
            Self::FitH(y) => (None, y),
            Self::FitV(x) => (x, None),
            Self::Point { x, y, .. } => (x, y),
            Self::Region(r) => {
                let dx = (crop.x0 - r.x1).max(r.x0 - crop.x1).max(0.);
                let dy = (crop.y0 - r.y1).max(r.y0 - crop.y1).max(0.);
                return dx * dx + dy * dy - r.intersect(crop).area();
            }
        };
        let dx = x.map_or(0., |v| v - v.clamp(crop.x0, crop.x1));
        let dy = y.map_or(0., |v| v - v.clamp(crop.y0, crop.y1));
        dx * dx + dy * dy
    }

    fn encode(self, target: &Placement) -> Vec<Object> {
        let id = Object::Reference(target.output);
        let crop = target.visible;
        let x_coord =
            |x: Option<f64>| x.map_or(Object::Null, |v| Object::Real(v.clamp(crop.x0, crop.x1)));
        let y_coord =
            |y: Option<f64>| y.map_or(Object::Null, |v| Object::Real(v.clamp(crop.y0, crop.y1)));
        match self {
            Self::FitH(y) => vec![id, "FitH".into(), y_coord(y)],
            Self::FitV(x) => vec![id, "FitV".into(), x_coord(x)],
            Self::Point { x, y, zoom } => vec![
                id,
                "XYZ".into(),
                x_coord(x),
                y_coord(y),
                zoom.map_or(Object::Null, Object::Real),
            ],
            Self::Region(r) if r.intersect(crop).area() > 0. => {
                let r = r.intersect(crop);
                vec![
                    id,
                    "FitR".into(),
                    r.x0.into(),
                    r.y0.into(),
                    r.x1.into(),
                    r.y1.into(),
                ]
            }
            _ => vec![id, "Fit".into()],
        }
    }
}

#[derive(Default)]
pub(super) struct Links {
    named: HashMap<Vec<u8>, Destination>,
    targets: HashMap<ObjectId, Vec<Placement>>,
}
impl Links {
    pub(super) fn new(pdf: &Pdf) -> Self {
        let mut links = Self::default();
        let Ok(root) = pdf.catalog() else {
            return links;
        };
        if let Ok(dests) = root.get_deref(b"Dests", pdf).and_then(Object::as_dict) {
            for (key, value) in dests.iter() {
                if let Some(dest) = destination(pdf, value) {
                    links.named.insert(key.clone(), dest);
                }
            }
        }
        // lopdf's named-destination helper drops view coordinates. Those
        // coordinates tell us which half of a split target the link belongs to.
        let Ok(tree) = root
            .get_deref(b"Names", pdf)
            .and_then(Object::as_dict)
            .and_then(|d| d.get(b"Dests"))
        else {
            return links;
        };
        let mut pending = vec![tree];
        let mut seen = HashSet::new();
        while let Some(node) = pending.pop() {
            let Ok((id, Object::Dictionary(dict))) = pdf.dereference(node) else {
                continue;
            };
            if id.is_some_and(|id| !seen.insert(id)) {
                continue;
            }
            if let Ok(kids) = dict.get_deref(b"Kids", pdf).and_then(Object::as_array) {
                pending.extend(kids);
            }
            if let Ok(entries) = dict.get_deref(b"Names", pdf).and_then(Object::as_array) {
                for [key, value] in entries.as_chunks::<2>().0 {
                    if let (Ok(key), Some(dest)) = (key.as_str(), destination(pdf, value)) {
                        links.named.insert(key.to_vec(), dest);
                    }
                }
            }
        }
        links
    }

    pub(super) fn place(
        &mut self,
        origin: *const super::Document,
        source: ObjectId,
        output: ObjectId,
        matrix: Affine,
        visible: Rect,
    ) {
        if visible.area() > 0. {
            self.targets.entry(source).or_default().push(Placement {
                origin,
                output,
                matrix,
                visible,
            });
        }
    }

    pub(super) fn bind(&mut self, pdf: &mut Pdf, check: &mut super::Check<'_>) -> Result<()> {
        for (&source, copies) in &self.targets {
            for page in copies {
                check()?;
                let mut annotations = Vec::new();
                for (index, annotation) in pdf
                    .get_page_annotations(source)
                    .unwrap_or_default()
                    .into_iter()
                    .enumerate()
                {
                    if index.is_multiple_of(128) {
                        check()?;
                    }
                    if let Some(link) = self.link(pdf, page, annotation) {
                        annotations.push(link);
                    }
                }
                if !annotations.is_empty() {
                    pdf.get_dictionary_mut(page.output)?
                        .set("Annots", annotations);
                }
            }
        }
        self.targets.clear();
        Ok(())
    }
    fn link(&self, pdf: &Pdf, page: &Placement, a: &Dictionary) -> Option<Object> {
        let flags = a.get_deref(b"F", pdf).and_then(Object::as_i64).unwrap_or(0);
        // Hidden or NoView annotations must not turn into active links.
        if flags & (2 | 32) != 0 || a.get_deref(b"Subtype", pdf).ok()?.as_name().ok()? != b"Link" {
            return None;
        }
        let original = rect(pdf, a.get_deref(b"Rect", pdf).ok()?)?;
        let bounds = page
            .matrix
            .transform_rect_bbox(original)
            .intersect(page.visible);
        if bounds.area() <= 0. {
            return None;
        }
        let mut link = dictionary! {
            "Type" => "Annot", "Subtype" => "Link", "Rect" => pdf_rect(bounds),
            "Border" => vec![0.into(),0.into(),0.into()]
        };
        let dest = if let Ok(action) = a.get_deref(b"A", pdf).and_then(Object::as_dict) {
            match action.get(b"S").ok()?.as_name().ok()? {
                b"GoTo" => action.get_deref(b"D", pdf).ok()?,
                b"URI" => {
                    let uri = action.get_deref(b"URI", pdf).ok()?.as_str().ok()?;
                    if ![b"https://".as_slice(), b"http://", b"mailto:"]
                        .iter()
                        .any(|scheme| {
                            uri.get(..scheme.len())
                                .is_some_and(|s| s.eq_ignore_ascii_case(scheme))
                        })
                    {
                        return None;
                    }
                    link.set(
                        "A",
                        dictionary! {"S"=>"URI","URI"=>Object::string_literal(uri)},
                    );
                    return Some(link.into());
                }
                _ => return None,
            }
        } else {
            a.get_deref(b"Dest", pdf).ok()?
        };
        let (source, view) = match dest {
            Object::Name(key) | Object::String(key, _) => *self.named.get(key)?,
            _ => destination(pdf, dest)?,
        };
        let (target, view) = self
            .targets
            .get(&source)?
            .iter()
            .map(|p| (p, view.placed(p.matrix)))
            .min_by(|(a, va), (b, vb)| {
                va.distance(a.visible)
                    .total_cmp(&vb.distance(b.visible))
                    // Prefer a destination in the same copy when a draft
                    // contains multiple complete copies of the same source.
                    .then_with(|| (a.origin != page.origin).cmp(&(b.origin != page.origin)))
                    .then_with(|| (a.output != page.output).cmp(&(b.output != page.output)))
            })?;
        link.set("Dest", view.encode(target));
        Some(link.into())
    }
}
