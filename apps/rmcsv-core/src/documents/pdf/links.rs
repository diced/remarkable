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

// Rebuild only the switch itself. Copying the source action can retain
// unrelated objects via Next, including pages outside the selection.
fn layer_switch(
    pdf: &Pdf,
    action: &Dictionary,
    selected: &dyn Fn(ObjectId) -> bool,
) -> Option<Dictionary> {
    let operations = action.get_deref(b"State", pdf).ok()?.as_array().ok()?;
    if operations.len() > 32_768 {
        return None;
    }
    let mut state = Vec::with_capacity(operations.len());
    for op in operations {
        let (id, value) = pdf.dereference(op).ok()?;
        if let Ok(name) = value.as_name() {
            if !matches!(name, b"ON" | b"OFF" | b"Toggle")
                || matches!(state.last(), Some(Object::Name(_)))
            {
                return None;
            }
            state.push(Object::Name(name.to_vec()));
        } else {
            // A partial action could enable a layer without disabling its peer.
            let id = id?;
            if state.is_empty() || !selected(id) {
                return None;
            }
            state.push(Object::Reference(id));
        }
    }
    if !matches!(state.last(), Some(Object::Reference(_))) {
        return None;
    }
    let mut switch = dictionary! {"S"=>"SetOCGState","State"=>state};
    if action.has(b"PreserveRB") {
        let preserve = action.get_deref(b"PreserveRB", pdf).ok()?.as_bool().ok()?;
        switch.set("PreserveRB", preserve);
    }
    Some(switch)
}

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
    legacy: HashMap<Vec<u8>, Destination>,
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
                    links.legacy.insert(key.clone(), dest);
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
                    if let Ok((_, key)) = pdf.dereference(key)
                        && let (Ok(key), Some(dest)) = (key.as_str(), destination(pdf, value))
                    {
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

    pub(super) fn bind(
        &mut self,
        pdf: &mut Pdf,
        check: &mut super::Check<'_>,
        selected: &dyn Fn(ObjectId) -> bool,
    ) -> Result<()> {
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
                    if let Some(link) = self.link(pdf, page, annotation, selected) {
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
    fn link(
        &self,
        pdf: &Pdf,
        page: &Placement,
        a: &Dictionary,
        selected: &dyn Fn(ObjectId) -> bool,
    ) -> Option<Object> {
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
            match action.get_deref(b"S", pdf).ok()?.as_name().ok()? {
                b"GoTo" => action.get_deref(b"D", pdf).ok()?,
                b"SetOCGState" => {
                    link.set("A", layer_switch(pdf, action, selected)?);
                    return Some(link.into());
                }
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
            // A name uses the legacy Dests dictionary. A string uses the
            // name tree, which can have a different target for the same text.
            Object::Name(key) => *self.legacy.get(key).or_else(|| self.named.get(key))?,
            Object::String(key, _) => *self.named.get(key)?,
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

#[cfg(test)]
mod tests {
    use super::*;
    use crate::documents::{Document, Format};

    #[test]
    fn named_destinations_keep_their_namespace_and_selected_targets() -> Result<()> {
        let mut pdf = Pdf::with_version("1.7");
        let root = pdf.new_object_id();
        let pages = [0; 3].map(|_| pdf.add_object(dictionary! {"Type"=>"Page","Parent"=>root}));
        pdf.objects.insert(
            root,
            dictionary! {
                "Type"=>"Pages", "Kids"=>pages.map(Object::Reference).to_vec(), "Count"=>3,
                "MediaBox"=>vec![0.into(), 0.into(), 100.into(), 100.into()]
            }
            .into(),
        );
        let fit = |index: usize| Object::Array(vec![pages[index].into(), "Fit".into()]);
        let key = pdf.add_object(Object::string_literal("indirect"));
        let tree = vec![key.into(), fit(1), Object::string_literal("same"), fit(1)];
        let catalog = pdf.add_object(dictionary! {
            "Type"=>"Catalog", "Pages"=>root, "Dests"=>dictionary!{"same"=>fit(0),"omit"=>fit(2)},
            "Names"=>dictionary!{"Dests"=>dictionary!{"Names"=>tree}}
        });
        pdf.trailer.set("Root", catalog);
        let action = pdf.add_object(Object::Name(b"URI".to_vec()));
        let mut links = Vec::new();
        for dest in [
            Some(Object::Name(b"same".to_vec())),
            Some(Object::string_literal("same")),
            Some(Object::string_literal("indirect")),
            Some(Object::Name(b"omit".to_vec())),
            None,
        ] {
            let mut link = dictionary! {
                "Subtype"=>"Link", "Rect"=>vec![5.into(), 5.into(), 20.into(), 20.into()]
            };
            if let Some(dest) = dest {
                link.set("Dest", dest);
            } else {
                link.set("A", dictionary!{"S"=>action,"URI"=>Object::string_literal("https://example.invalid/")});
            }
            links.push(Object::Reference(pdf.add_object(link)));
        }
        pdf.get_dictionary_mut(pages[0])?.set("Annots", links);
        let mut bytes = Vec::new();
        pdf.save_to(&mut bytes)?;
        let doc = Document::local_pdf(bytes)?;
        let output = doc.export(Format::Pdf, &[1, 0], "Links", |_, _| Ok(()))?;
        let pdf = Pdf::load_mem(&output.bytes)?;
        let pages = pdf.get_pages();
        let links = pdf.get_page_annotations(pages[&2])?;
        assert_eq!(links.len(), 4);
        for (link, page) in links.iter().zip([2, 1, 1]) {
            assert_eq!(
                link.get(b"Dest")?.as_array()?[0].as_reference()?,
                pages[&page]
            );
        }
        assert_eq!(links[3].get(b"A")?.as_dict()?.get(b"S")?.as_name()?, b"URI");
        Ok(())
    }
}
