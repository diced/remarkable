//! Assemble independent sheets. Source PDF pages stay vector-backed Form XObjects.
//! Only resources reachable from selected sheets survive the final prune.
mod links;

use super::{
    Check, Document, Export, ExportInfo, OutputPage, PT, Page, Paper, draw_svg,
    export::{LIMIT, RASTER_WIDTH},
    svg_tree,
};
use anyhow::{Context, Result, ensure};
use kurbo::{Affine, Rect};
use lopdf::{Dictionary, Document as Pdf, Object, ObjectId, Stream, dictionary};
use std::{
    collections::{BTreeMap, HashMap, HashSet},
    fmt::Write,
};

struct Source {
    pages: Vec<ObjectId>,
    links: links::Links,
    layers: Option<Layers>,
}

// A page Form keeps its optional content references but loses the source
// catalog. Rebuild the default configuration using only groups reachable
// from the exported sheets, including for each PDF in a ZIP.
struct Layers {
    visible: BTreeMap<ObjectId, bool>,
    locked: Vec<ObjectId>,
    radio: Vec<Vec<ObjectId>>,
    intent: Vec<Object>,
    usage: Vec<(Dictionary, Vec<ObjectId>)>,
}

// The reader identifies groups by the dictionaries in the open document.
// Assembly uses object IDs, which survive import and renumbering.
pub(super) fn layer_defaults<K: Ord, I: Iterator<Item = Result<K>>>(
    base: &[u8],
    groups: impl Iterator<Item = Result<K>>,
    on: I,
    off: I,
) -> Result<BTreeMap<K, bool>> {
    let initial = match base {
        b"ON" => true,
        b"OFF" => false,
        _ => anyhow::bail!("Invalid layer base state"),
    };
    let mut visible = BTreeMap::new();
    for id in groups {
        visible.insert(id?, initial);
    }
    for (ids, state) in [(on, true), (off, false)] {
        for id in ids {
            *visible.get_mut(&id?).context("Unknown layer")? = state;
        }
    }
    Ok(visible)
}

impl Layers {
    fn read(pdf: &Pdf) -> Result<Option<Self>> {
        let catalog = pdf.catalog()?;
        if !catalog.has(b"OCProperties") {
            return Ok(None);
        }
        let properties = catalog.get_deref(b"OCProperties", pdf)?;
        if matches!(properties, Object::Null) {
            return Ok(None);
        }
        let properties = properties.as_dict()?;
        let defaults = properties.get_deref(b"D", pdf)?.as_dict()?;
        let base = if defaults.has(b"BaseState") {
            defaults.get_deref(b"BaseState", pdf)?.as_name()?
        } else {
            b"ON"
        };
        let groups = properties
            .get_deref(b"OCGs", pdf)?
            .as_array()?
            .iter()
            .map(|group| {
                let id = group.as_reference()?;
                ensure!(
                    pdf.get_dictionary(id)?.has_type(b"OCG"),
                    "Invalid PDF layer"
                );
                Ok(id)
            });
        let overrides = |key: &[u8]| -> Result<_> {
            let list = if defaults.has(key) {
                defaults.get_deref(key, pdf)?.as_array()?.as_slice()
            } else {
                &[]
            };
            Ok(list.iter().map(|id| Ok(id.as_reference()?)))
        };
        let visible = layer_defaults(base, groups, overrides(b"ON")?, overrides(b"OFF")?)?;
        let mut locked = Vec::new();
        if defaults.has(b"Locked") {
            for group in defaults.get_deref(b"Locked", pdf)?.as_array()? {
                let id = group.as_reference()?;
                ensure!(visible.contains_key(&id), "Unknown locked layer");
                locked.push(id);
            }
        }
        // Radio buttons can share indirect arrays. Bound their expanded size.
        let mut radio = Vec::new();
        if defaults.has(b"RBGroups") {
            let mut budget = 1_000_000usize;
            for set in defaults.get_deref(b"RBGroups", pdf)?.as_array()? {
                let refs = pdf.dereference(set)?.1.as_array()?;
                budget = budget
                    .checked_sub(refs.len() + 1)
                    .context("Too many layer switches")?;
                let mut members = Vec::with_capacity(refs.len());
                for group in refs {
                    let id = group.as_reference()?;
                    ensure!(visible.contains_key(&id), "Unknown layer in radio group");
                    members.push(id);
                }
                if members.len() > 1 {
                    radio.push(members);
                }
            }
        }
        // A rule can refer to the same large name or array many times.
        // Bound expansion when normalizing indirect entries to plain names.
        let mut name_budget = 4usize << 20;
        let mut name = |v: &Object| -> Result<Object> {
            let bytes = pdf.dereference(v)?.1.as_name()?;
            name_budget = name_budget
                .checked_sub(bytes.len() + size_of::<Object>())
                .context("Oversized layer metadata")?;
            Ok(Object::Name(bytes.to_vec()))
        };
        let mut names = |value: &Object| -> Result<Vec<Object>> {
            let values = match value {
                Object::Array(a) => a.as_slice(),
                _ => std::slice::from_ref(value),
            };
            values.iter().map(&mut name).collect()
        };
        let intent = if defaults.has(b"Intent") {
            names(defaults.get_deref(b"Intent", pdf)?)?
        } else {
            vec!["View".into()]
        };
        let mut usage = Vec::new();
        if defaults.has(b"AS") {
            let mut budget = 1_000_000usize;
            for entry in defaults.get_deref(b"AS", pdf)?.as_array()? {
                let rule = pdf.dereference(entry)?.1.as_dict()?;
                let event = rule.get_deref(b"Event", pdf)?.as_name()?;
                ensure!(
                    matches!(event, b"View" | b"Print" | b"Export"),
                    "Invalid layer event"
                );
                let categories = names(rule.get_deref(b"Category", pdf)?)?;
                // An omitted OCGs list applies to this source's groups only.
                let mut groups = Vec::new();
                if rule.has(b"OCGs") {
                    let refs = rule.get_deref(b"OCGs", pdf)?.as_array()?;
                    budget = budget
                        .checked_sub(refs.len())
                        .context("Too many layer rules")?;
                    for group in refs {
                        let id = group.as_reference()?;
                        ensure!(visible.contains_key(&id), "Unknown layer in usage rule");
                        groups.push(id);
                    }
                } else {
                    budget = budget
                        .checked_sub(visible.len())
                        .context("Too many layer rules")?;
                    groups.extend(visible.keys().copied());
                }
                let rule =
                    dictionary! {"Event"=>Object::Name(event.to_vec()), "Category"=>categories};
                usage.push((rule, groups));
            }
        }
        Ok(Some(Self {
            visible,
            locked,
            radio,
            intent,
            usage,
        }))
    }

    fn apply(pdf: &mut Pdf, sources: &[Source]) -> Result<()> {
        let mut groups = Vec::new();
        let mut off = Vec::new();
        let mut locked = Vec::new();
        let mut radio = Vec::new();
        let mut usage = Vec::new();
        let mut intent = None;
        for layers in sources.iter().filter_map(|s| s.layers.as_ref()) {
            let start = groups.len();
            for (&id, &visible) in &layers.visible {
                if pdf.objects.contains_key(&id) {
                    groups.push(Object::Reference(id));
                    if !visible {
                        off.push(Object::Reference(id));
                    }
                }
            }
            if groups.len() == start {
                continue;
            }
            ensure!(
                intent.is_none_or(|prior| prior == &layers.intent),
                "Incompatible PDF layer intents"
            );
            intent = Some(&layers.intent);
            let retained = |ids: &[ObjectId]| -> Vec<Object> {
                ids.iter()
                    .filter(|id| pdf.objects.contains_key(id))
                    .copied()
                    .map(Object::Reference)
                    .collect()
            };
            locked.extend(retained(&layers.locked));
            for ids in &layers.radio {
                let selected = retained(ids);
                if selected.len() > 1 {
                    radio.push(Object::Array(selected));
                }
            }
            for (rule, ids) in &layers.usage {
                let selected = retained(ids);
                if !selected.is_empty() {
                    let mut rule = rule.clone();
                    rule.set("OCGs", selected);
                    usage.push(Object::Dictionary(rule));
                }
            }
        }
        if let Some(intent) = intent {
            let defaults = dictionary! {
                "BaseState"=>"ON", "OFF"=>off, "Intent"=>intent.clone(),
                "Order"=>groups.clone(), "Locked"=>locked, "RBGroups"=>radio, "AS"=>usage
            };
            pdf.catalog_mut()?
                .set("OCProperties", dictionary! {"OCGs"=>groups,"D"=>defaults});
        }
        Ok(())
    }
}

fn import(dst: &mut Pdf, bytes: &[u8], check: &mut Check<'_>) -> Result<Source> {
    let mut src = Pdf::load_mem(bytes)?;
    ensure!(!src.is_encrypted(), "Cannot assemble an encrypted PDF");
    ensure!(src.objects.len() <= 1_000_000, "Oversized PDF object table");
    check()?;
    src.renumber_objects_with(dst.max_id + 1);
    check()?;
    let pages: Vec<_> = src.page_iter().take(20_001).collect();
    ensure!(
        (1..=20_000).contains(&pages.len()),
        "Invalid PDF page count"
    );
    let links = links::Links::new(&src);
    let layers = Layers::read(&src)
        .context("Cannot preserve PDF layer visibility. Export Original PDF instead.")?;
    check()?;
    dst.max_id = src.max_id;
    dst.objects.extend(src.objects);
    Ok(Source {
        pages,
        links,
        layers,
    })
}

fn inherited<'a>(pdf: &'a Pdf, mut page: ObjectId, key: &[u8]) -> Option<&'a Object> {
    for _ in 0..64 {
        let dict = pdf.get_dictionary(page).ok()?;
        if let Ok(v) = dict.get(key)
            && let Ok((_, value)) = pdf.dereference(v)
            && !matches!(value, Object::Null)
        {
            return Some(v);
        }
        page = dict.get(b"Parent").ok()?.as_reference().ok()?;
    }
    None
}
fn rect(pdf: &Pdf, obj: &Object) -> Option<Rect> {
    let a = pdf.dereference(obj).ok()?.1.as_array().ok()?;
    let get = |i: usize| pdf.dereference(a.get(i)?).ok()?.1.as_float_f64().ok();
    let r = Rect::new(get(0)?, get(1)?, get(2)?, get(3)?).abs();
    (r.is_finite() && r.width() > 0. && r.height() > 0.).then_some(r)
}
fn pdf_rect(r: Rect) -> Object {
    Object::Array([r.x0, r.y0, r.x1, r.y1].map(Object::Real).to_vec())
}

// Compress as each sheet is produced, so a long export never retains all
// decoded page images and content streams in memory at once.
fn add_stream(pdf: &mut Pdf, dict: Dictionary, bytes: Vec<u8>) -> Result<ObjectId> {
    let mut stream = Stream::new(dict, bytes);
    stream.compress()?;
    Ok(pdf.add_object(stream))
}

fn page_content(
    pdf: &Pdf,
    page: ObjectId,
    dict: &mut Dictionary,
    check: &mut Check<'_>,
) -> Result<Vec<u8>> {
    const MAX: usize = 64 << 20;
    let streams = pdf.get_page_contents(page);
    let mut data = Vec::new();
    for (i, &id) in streams.iter().enumerate() {
        check()?;
        if i > 0 {
            data.push(b'\n');
        }
        let stream = pdf.get_object(id)?.as_stream()?;
        let remaining = MAX.checked_sub(data.len()).context("Oversized PDF page")?;
        let decoded = stream
            .get_plain_content_with_limit(remaining)
            .context("Unable to decode PDF page content")?;
        if streams.len() == 1 {
            // Preserve a validated stream's encoding instead of compressing
            // every page of an already compressed PDF all over again.
            if let Ok(filter) = stream.dict.get(b"Filter") {
                dict.set("Filter", filter.clone());
                if let Ok(params) = stream.dict.get(b"DecodeParms") {
                    dict.set("DecodeParms", params.clone());
                }
                return Ok(stream.content.clone());
            }
            return Ok(decoded);
        }
        data.extend_from_slice(&decoded);
    }
    Ok(data)
}

#[derive(Clone, Copy)]
struct Form {
    id: ObjectId,
    geometry: PageBox,
}

#[derive(Clone, Copy)]
pub(super) struct PageBox {
    pub bounds: Rect,
    pub turn: i64,
}

impl PageBox {
    pub fn read(pdf: &Pdf, page: ObjectId) -> Result<Self> {
        let media = inherited(pdf, page, b"MediaBox")
            .and_then(|v| rect(pdf, v))
            .context("Missing PDF media box")?;
        let bounds = inherited(pdf, page, b"CropBox")
            .and_then(|v| rect(pdf, v))
            .map_or(media, |r| media.intersect(r));
        ensure!(
            bounds.width() > 0. && bounds.height() > 0.,
            "Empty PDF crop box"
        );
        let turn = inherited(pdf, page, b"Rotate")
            .and_then(|v| pdf.dereference(v).ok().map(|(_, value)| value))
            .and_then(|v| v.as_i64().ok())
            .unwrap_or(0)
            .rem_euclid(360);
        Ok(Self { bounds, turn })
    }
    pub fn placement(&self, dest: Rect) -> Affine {
        // Normalize to a unit square before applying the PDF's clockwise rotation.
        let turn = match self.turn {
            90 => Affine::new([0., -1., 1., 0., 0., 1.]),
            180 => Affine::new([-1., 0., 0., -1., 1., 1.]),
            270 => Affine::new([0., 1., -1., 0., 1., 0.]),
            _ => Affine::IDENTITY,
        };
        Affine::translate((dest.x0, dest.y0))
            * Affine::scale_non_uniform(dest.width(), dest.height())
            * turn
            * Affine::scale_non_uniform(1. / self.bounds.width(), 1. / self.bounds.height())
            * Affine::translate((-self.bounds.x0, -self.bounds.y0))
    }
}

impl Form {
    fn new(pdf: &mut Pdf, page: ObjectId, overlay: bool, check: &mut Check<'_>) -> Result<Self> {
        let geometry = PageBox::read(pdf, page)?;
        // Preserve indirect references so pages sharing a font or image
        // dictionary share it in the output too.
        let resources = inherited(pdf, page, b"Resources")
            .cloned()
            .unwrap_or_else(|| dictionary! {}.into());
        let mut dict = dictionary! {
            "Type" => "XObject", "Subtype" => "Form", "FormType" => 1,
            "Resources" => resources, "BBox" => pdf_rect(geometry.bounds)
        };
        // Highlighter strokes must blend with the PDF underneath them.
        // Preserve a source page's transparency group but never isolate the ink.
        if !overlay && let Ok(group) = pdf.get_dictionary(page)?.get(b"Group") {
            dict.set("Group", group.clone());
        }
        let bytes = page_content(pdf, page, &mut dict, check)?;
        check()?;
        let id = add_stream(pdf, dict, bytes)?;
        Ok(Self { id, geometry })
    }
    fn placement(&self, dest: Rect) -> Affine {
        self.geometry.placement(dest)
    }
}

fn vector(pdf: &mut Pdf, tree: &resvg::usvg::Tree, check: &mut Check<'_>) -> Result<Form> {
    let data = svg2pdf::to_pdf(
        tree,
        svg2pdf::ConversionOptions::default(),
        svg2pdf::PageOptions::default(),
    )
    .map_err(|error| anyhow::anyhow!("Cannot convert ink to PDF. {error}"))?;
    check()?;
    let src = import(pdf, &data, check)?;
    Form::new(pdf, src.pages[0], true, check)
}

fn draw(commands: &mut String, name: &str, matrix: Affine) -> Result<()> {
    let [a, b, c, d, x, y] = matrix.as_coeffs();
    ensure!(matrix.is_finite(), "Invalid page placement");
    writeln!(
        commands,
        "q {a:.9} {b:.9} {c:.9} {d:.9} {x:.9} {y:.9} cm /{name} Do Q"
    )?;
    Ok(())
}

// Keep the original PDF selectable and flatten only the transparent overlay.
fn raster(
    pdf: &mut Pdf,
    page: &Page,
    tree: &resvg::usvg::Tree,
    backdrop: Option<resvg::tiny_skia::Pixmap>,
    check: &mut Check<'_>,
) -> Result<ObjectId> {
    check()?;
    let mut image = match &backdrop {
        Some(original) => original.clone(),
        None => page.canvas(RASTER_WIDTH)?,
    };
    draw_svg(&mut image, tree);
    check()?;
    // Darken needs the real PDF colors. Leave unchanged pixels transparent
    // so text and linework still come from the underlying vector page.
    if let Some(original) = backdrop {
        for (pixel, base) in image.pixels_mut().iter_mut().zip(original.pixels()) {
            if pixel == base {
                *pixel = resvg::tiny_skia::PremultipliedColorU8::TRANSPARENT;
            }
        }
    }
    let count = image.pixels().len();
    let mut color = Vec::with_capacity(3 * count);
    let mut alpha = Vec::with_capacity(count);
    for px in image.pixels() {
        let c = px.demultiply();
        color.extend_from_slice(&[c.red(), c.green(), c.blue()]);
        alpha.push(c.alpha());
    }
    let mut dict = dictionary! {
        "Type" => "XObject", "Subtype" => "Image", "Interpolate" => true,
        "Width" => image.width(), "Height" => image.height(),
        "ColorSpace" => "DeviceRGB", "BitsPerComponent" => 8
    };
    drop(image);
    check()?;
    if alpha.iter().any(|&a| a != 255) {
        let mut mask = dict.clone();
        mask.set("ColorSpace", "DeviceGray");
        dict.set("SMask", add_stream(pdf, mask, alpha)?);
        check()?;
    }
    add_stream(pdf, dict, color)
}

fn source_rect(page: &Page) -> Rect {
    let geo = &page.geometry;
    let left = geo.left * PT;
    let top = page.height - geo.top * PT;
    Rect::new(left, top - geo.base.1 * PT, left + geo.base.0 * PT, top)
}

fn cropped(page: &Page, crop: [f64; 4]) -> Result<Rect> {
    let [l, t, r, b] = crop;
    ensure!(
        crop.iter().all(|&v| v >= 0.) && l + r < 100. && t + b < 100.,
        "Invalid page crop"
    );
    Ok(Rect::new(
        page.width * l / 100.,
        page.height * b / 100.,
        page.width * (1. - r / 100.),
        page.height * (1. - t / 100.),
    ))
}

fn note(commands: &mut String, paper: Paper, page: &Page) -> Result<()> {
    if paper == Paper::Lined {
        let mut y = page.height - 36.;
        commands.push_str("0.82 G 0.45 w\n");
        while y > 12. {
            writeln!(commands, "12 {y} m {} {y} l S", (page.width - 12.).max(12.))?;
            y -= 18.;
        }
    }
    Ok(())
}

#[derive(Default)]
struct Sheet {
    commands: String,
    forms: Dictionary,
}

#[derive(Hash, PartialEq, Eq)]
enum ArtworkKey<'a> {
    Sheet(*const Page),
    Paper(*const Document, &'a str),
}

struct Builder<'a> {
    pdf: Pdf,
    root: ObjectId,
    slots: Vec<ObjectId>,
    sources: Vec<Source>,
    // Identical plain PDFs can share objects and resolve links across copies.
    // Independent imports of a layered PDF need independent switches.
    inputs: BTreeMap<&'a super::Files, usize>,
    documents: HashMap<*const Document, usize>,
    originals: HashMap<ObjectId, Form>,
    artwork: HashMap<ArtworkKey<'a>, (ObjectId, Affine)>,
    warnings: Vec<String>,
}

impl<'a> Builder<'a> {
    fn new(count: usize) -> Self {
        let mut pdf = Pdf::with_version("1.7");
        let root = pdf.new_object_id();
        let slots: Vec<_> = (0..count).map(|_| pdf.new_object_id()).collect();
        let kids: Vec<_> = slots.iter().copied().map(Object::Reference).collect();
        pdf.objects.insert(
            root,
            dictionary! {"Type"=>"Pages","Count"=>count as i64,"Kids"=>kids}.into(),
        );
        let catalog = pdf.add_object(dictionary! {"Type"=>"Catalog","Pages"=>root});
        pdf.trailer.set("Root", catalog);
        Self {
            pdf,
            root,
            slots,
            sources: Vec::new(),
            inputs: BTreeMap::new(),
            documents: HashMap::new(),
            originals: HashMap::new(),
            artwork: HashMap::new(),
            warnings: Vec::new(),
        }
    }

    fn warn(&mut self, s: &str) {
        if !self.warnings.iter().any(|w| w == s) {
            self.warnings.push(s.to_string())
        }
    }
    fn prepare(&mut self, item: &OutputPage<'a>, check: &mut Check<'_>) -> Result<()> {
        let p = item.doc.page(item.index)?;
        if item.note.is_some() {
            return Ok(());
        }
        let key = std::ptr::from_ref(item.doc);
        if p.visible_source().is_some()
            && let std::collections::hash_map::Entry::Vacant(entry) = self.documents.entry(key)
        {
            // Compare the full input only once per document, never once per page.
            let index = match self.inputs.entry(&item.doc.files) {
                std::collections::btree_map::Entry::Occupied(existing) => *existing.get(),
                std::collections::btree_map::Entry::Vacant(new) => {
                    let bytes = item.doc.original().context("Missing original PDF")?;
                    let index = self.sources.len();
                    let source = import(&mut self.pdf, bytes, check)?;
                    if source.layers.is_none() {
                        new.insert(index);
                    }
                    self.sources.push(source);
                    index
                }
            };
            entry.insert(index);
        }
        Ok(())
    }

    fn page(
        &mut self,
        item: &OutputPage<'a>,
        p: &'a Page,
        slot: ObjectId,
        crop: Rect,
        check: &mut Check<'_>,
    ) -> Result<Sheet> {
        let mut sheet = Sheet::default();
        // Give cropped pages their actual paper dimensions. Link coordinates
        // live outside the page stream and need the same translation.
        let offset = Affine::translate((-crop.x0, -crop.y0));
        if crop.x0 != 0. || crop.y0 != 0. {
            writeln!(sheet.commands, "1 0 0 1 {:.9} {:.9} cm", -crop.x0, -crop.y0)?;
        }
        if let Some(paper) = item.note {
            note(&mut sheet.commands, paper, p)?;
            return Ok(sheet);
        }
        if let Some(i) = p.visible_source() {
            let origin = std::ptr::from_ref(item.doc);
            let source = self
                .documents
                .get(&origin)
                .and_then(|&index| self.sources.get_mut(index))
                .context("Missing original PDF")?;
            let id = *source.pages.get(i).context("Missing original PDF page")?;
            if let std::collections::hash_map::Entry::Vacant(entry) = self.originals.entry(id) {
                // Markup and links are rebuilt independently of the page
                // stream. Flattening conditional annotations could reveal them.
                if source.layers.is_some() {
                    ensure!(
                        !self
                            .pdf
                            .get_page_annotations(id)?
                            .iter()
                            .any(|a| a.has(b"OC")),
                        "Cannot preserve layered PDF annotations. Export Original PDF instead."
                    );
                }
                entry.insert(Form::new(&mut self.pdf, id, false, check)?);
            }
            let form = &self.originals[&id];
            let bounds = source_rect(p);
            let matrix = form.placement(bounds);
            sheet.forms.set("Original", form.id);
            draw(&mut sheet.commands, "Original", matrix)?;
            source.links.place(
                origin,
                id,
                slot,
                offset * matrix,
                offset.transform_rect_bbox(bounds.intersect(crop)),
            );
            if p.markup.incomplete {
                self.warn(super::markup::Markup::WARNING);
            }
            if !p.needs_artwork() {
                return Ok(sheet);
            }
        }
        // Without a scene or PDF, the document defines the sheet size and
        // template assets. Convert identical paper just once, even across
        // different page IDs. Split sheets can always reuse their own layer.
        let key = if p.scene.is_none() && p.source.is_none() && p.markup.svg.is_empty() {
            ArtworkKey::Paper(std::ptr::from_ref(item.doc), p.template.trim())
        } else {
            ArtworkKey::Sheet(std::ptr::from_ref(p))
        };
        let (id, matrix) = if let Some(&layer) = self.artwork.get(&key) {
            layer
        } else {
            let layer = self.layer(item.doc, p, check)?;
            self.artwork.insert(key, layer);
            layer
        };
        sheet.forms.set("Ink", id);
        draw(&mut sheet.commands, "Ink", matrix)?;
        Ok(sheet)
    }

    fn layer(
        &mut self,
        doc: &Document,
        p: &Page,
        check: &mut Check<'_>,
    ) -> Result<(ObjectId, Affine)> {
        check()?;
        let art = doc.artwork(p)?;
        for warning in &art.warnings {
            self.warn(warning)
        }
        let full = Rect::new(0., 0., p.width, p.height);
        check()?;
        let tree = svg_tree(&art)?;
        check()?;
        // A cancelled conversion must not trigger a full raster fallback.
        let mut interrupted = false;
        match vector(&mut self.pdf, &tree, &mut || {
            check().inspect_err(|_| interrupted = true)
        }) {
            Ok(form) => return Ok((form.id, form.placement(full))),
            Err(error) if interrupted => return Err(error),
            Err(_) => (),
        }
        check()?;
        self.warn("Complex page artwork was rasterized in this PDF.");
        let backdrop = if p.visible_source().is_some() && art.svg.contains("mix-blend-mode:darken")
        {
            Some(doc.renderer().surface(p, RASTER_WIDTH)?)
        } else {
            None
        };
        Ok((
            raster(&mut self.pdf, p, &tree, backdrop, check)?,
            Affine::scale_non_uniform(p.width, p.height),
        ))
    }

    fn insert(
        &mut self,
        item: &OutputPage<'a>,
        position: usize,
        check: &mut Check<'_>,
    ) -> Result<()> {
        check()?;
        let p = item.doc.page(item.index)?;
        let crop = cropped(p, item.crop)?;
        let sheet = self.page(item, p, self.slots[position], crop, check)?;
        let contents = self
            .pdf
            .add_object(Stream::new(dictionary! {}, sheet.commands.into_bytes()));
        let paper = pdf_rect(Rect::new(0., 0., crop.width(), crop.height()));
        let page = dictionary! {
            "Type" => "Page", "Parent" => self.root,
            "MediaBox" => paper.clone(), "CropBox" => paper, "Contents" => contents,
            "Resources" => dictionary! { "XObject" => sheet.forms }
        };
        self.pdf.objects.insert(self.slots[position], page.into());
        Ok(())
    }

    fn bind_links(&mut self, check: &mut Check<'_>) -> Result<()> {
        // Only controls for existing artwork may survive. A switch on a
        // selected page must not pull an omitted page's layer into the file.
        let mut selected = HashSet::new();
        if self.sources.iter().any(|s| s.layers.is_some()) {
            check()?;
            selected.extend(self.pdf.traverse_objects(|_| {}));
        }
        for source in &mut self.sources {
            source.links.bind(&mut self.pdf, check, &|id| {
                selected.contains(&id)
                    && source
                        .layers
                        .as_ref()
                        .is_some_and(|layers| layers.visible.contains_key(&id))
            })?;
        }
        Ok(())
    }
}

pub fn assemble(
    items: &[OutputPage<'_>],
    progress: impl FnMut(usize, usize) -> Result<()>,
) -> Result<Export> {
    let mut bytes = Vec::new();
    let info = assemble_to(items, &mut bytes, LIMIT, progress)?;
    Ok(info.with_bytes(bytes))
}

/// Write the finished PDF without allocating a second copy for a file export.
/// Callers sending a copy to the tablet supply the smaller upload limit.
pub fn assemble_to(
    items: &[OutputPage<'_>],
    writer: impl std::io::Write,
    limit: usize,
    progress: impl FnMut(usize, usize) -> Result<()>,
) -> Result<ExportInfo> {
    assemble_to_checked(items, writer, limit, progress, || Ok(()))
}

/// Poll cancellation within a sheet and during finalization without generating
/// additional progress events for callers that display a page count.
pub fn assemble_to_checked(
    items: &[OutputPage<'_>],
    writer: impl std::io::Write,
    limit: usize,
    mut progress: impl FnMut(usize, usize) -> Result<()>,
    mut check: impl FnMut() -> Result<()>,
) -> Result<ExportInfo> {
    check()?;
    ensure!(
        !items.is_empty() && items.len() <= 20_000,
        "Select between 1 and 20,000 pages"
    );
    let mut builder = Builder::new(items.len());
    for (i, item) in items.iter().enumerate() {
        progress(i + 1, items.len())?;
        check()?;
        builder.prepare(item, &mut check)?;
        builder.insert(item, i, &mut check)?;
    }
    progress(items.len(), items.len())?;
    builder.bind_links(&mut check)?;
    let mut out = super::output::Limited::new(writer, limit.min(LIMIT));
    finish(
        builder.pdf,
        &builder.sources,
        builder.warnings,
        &mut out,
        || progress(items.len(), items.len()),
        &mut check,
    )
}

// Keep the original PDF parsed once for the whole ZIP. Every output has a
// single page tree, so links never pull the other pages into an entry.
pub(super) fn individual(
    doc: &Document,
) -> impl FnMut(usize, &mut dyn std::io::Write, &mut Check<'_>, &mut Check<'_>) -> Result<ExportInfo> + '_
{
    let mut state = None;
    move |index, writer, progress, check| {
        let builder = state.get_or_insert_with(|| Builder::new(1));
        let item = OutputPage {
            doc,
            index,
            crop: [0.; 4],
            note: None,
        };
        builder.originals.clear();
        builder.artwork.clear();
        builder.prepare(&item, check)?;
        let source_end = builder.pdf.max_id;
        builder.insert(&item, 0, check)?;
        builder.bind_links(check)?;

        // Move this page's generated streams and clone only the original
        // resources reachable from it. Keep the parsed source for the next page.
        let pool = &mut builder.pdf;
        check()?;
        let used = pool.traverse_objects(|_| {});
        let mut part = Pdf::with_version("1.7");
        part.trailer = pool.trailer.clone();
        part.objects = pool.objects.split_off(&(source_end + 1, 0));
        pool.max_id = source_end;
        for id in used {
            check()?;
            if let Some(object) = pool.objects.get(&id) {
                part.objects.insert(id, object.clone());
            }
        }
        finish(
            part,
            &builder.sources,
            std::mem::take(&mut builder.warnings),
            writer,
            progress,
            check,
        )
    }
}

fn finish(
    mut pdf: Pdf,
    sources: &[Source],
    warnings: Vec<String>,
    mut writer: &mut dyn std::io::Write,
    mut progress: impl FnMut() -> Result<()>,
    check: &mut Check<'_>,
) -> Result<ExportInfo> {
    // Large PDFs can spend longer finalizing than placing the pages.
    progress()?;
    check()?;
    pdf.prune_objects();
    Layers::apply(&mut pdf, sources)?;
    check()?;
    pdf.renumber_objects();
    progress()?;
    // Match lopdf's best-effort Document::compress, checking between streams.
    for object in pdf.objects.values_mut() {
        if let Object::Stream(stream) = object
            && stream.allows_compression
        {
            check()?;
            let _ = stream.compress();
        }
    }
    progress()?;
    check()?;
    pdf.save_to(&mut writer)?;
    progress()?;
    check()?;
    Ok(ExportInfo {
        extension: "pdf",
        warnings,
    })
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::documents::Format;
    use std::io::{Cursor, Read};
    use zip::ZipArchive;

    fn layered(first_on: bool, annotation: bool) -> Result<Document> {
        let mut pdf = Pdf::with_version("1.7");
        let pages = pdf.new_object_id();
        let mut children = Vec::new();
        let mut layers = Vec::new();
        for label in ["first", "second"] {
            let group =
                pdf.add_object(dictionary! {"Type"=>"OCG", "Name"=>Object::string_literal(label)});
            layers.push(Object::Reference(group));
            let content = pdf.add_object(Stream::new(
                dictionary! {},
                b"/OC /Layer BDC 0 0 1 rg 0 0 100 100 re f EMC".to_vec(),
            ));
            let resources = dictionary! {"Properties"=>dictionary!{"Layer"=>group}};
            let mut page = dictionary! {
                "Type"=>"Page", "Parent"=>pages, "Resources"=>resources, "Contents"=>content,
                "MediaBox"=>vec![0.into(),0.into(),100.into(),100.into()]
            };
            if annotation {
                let stroke = |y: i64| {
                    dictionary! {
                        "Type"=>"Annot", "Subtype"=>"Ink", "BS"=>dictionary!{"W"=>8},
                        "Rect"=>vec![5.into(), (y-5).into(), 95.into(), (y+5).into()],
                        "InkList"=>vec![Object::Array(vec![10.into(),y.into(),90.into(),y.into()])]
                    }
                };
                let mut layer = stroke(50);
                layer.set("OC", group);
                let mut marks = vec![
                    pdf.add_object(stroke(75)).into(),
                    pdf.add_object(layer).into(),
                ];
                if label == "second" {
                    let mut conditional = stroke(25);
                    conditional.set("OC", dictionary! {"Type"=>"OCMD", "OCGs"=>group});
                    marks.push(pdf.add_object(conditional).into());
                }
                page.set("Annots", marks);
            }
            children.push(Object::Reference(pdf.add_object(page)));
        }
        let rule = dictionary! {"Event"=>"Print","Category"=>vec!["Print".into()]};
        let mut config = dictionary! {"AS"=>vec![Object::Dictionary(rule)]};
        if !annotation {
            let radio = pdf.add_object(Object::Array(layers.clone()));
            config.set("RBGroups", vec![Object::Reference(radio)]);
            let mut links = Vec::new();
            // One valid switch and one invalid page reference. Neither a
            // malformed target nor a chained action may retain another page.
            for target in [layers[1].clone(), children[1].clone()] {
                let switch = dictionary! {
                    "S"=>"SetOCGState", "State"=>vec!["ON".into(), target], "PreserveRB"=>true,
                    "Next"=>dictionary!{"S"=>"GoTo", "D"=>vec![children[1].clone(),"Fit".into()]}
                };
                links.push(Object::Reference(pdf.add_object(dictionary! {
                    "Type"=>"Annot","Subtype"=>"Link","Rect"=>vec![0.into(),0.into(),10.into(),10.into()],
                    "A"=>switch
                })));
            }
            pdf.get_dictionary_mut(children[0].as_reference()?)?
                .set("Annots", links);
        }
        pdf.objects.insert(
            pages,
            dictionary! {"Type"=>"Pages","Kids"=>children,"Count"=>2}.into(),
        );
        if first_on {
            config.set("BaseState", "OFF");
            config.set("ON", vec![layers[0].clone()]);
        } else {
            config.set("OFF", vec![layers[0].clone()]);
            config.set("Locked", vec![layers[0].clone()]);
        }
        let properties = pdf.add_object(dictionary! {"OCGs"=>layers,"D"=>config});
        let catalog = pdf
            .add_object(dictionary! {"Type"=>"Catalog","Pages"=>pages,"OCProperties"=>properties});
        pdf.trailer.set("Root", catalog);
        let mut bytes = Vec::new();
        pdf.save_to(&mut bytes)?;
        Document::local_pdf(bytes)
    }

    #[test]
    fn mixed_pdf_layers_keep_their_visibility_without_omitted_groups() -> Result<()> {
        let hidden = layered(false, false)?;
        let visible = layered(true, false)?;
        let pages = [&hidden, &visible].map(|doc| OutputPage {
            doc,
            index: 0,
            crop: [0.; 4],
            note: None,
        });
        let out = assemble(&pages, |_, _| Ok(()))?;
        let pdf = Pdf::load_mem(&out.bytes)?;
        let props = pdf.catalog()?.get_deref(b"OCProperties", &pdf)?.as_dict()?;
        let groups = props.get(b"OCGs")?.as_array()?;
        assert_eq!(groups.len(), 2);
        let config = props.get(b"D")?.as_dict()?;
        assert_eq!(config.get(b"OFF")?.as_array()?, &groups[..1]);
        assert_eq!(config.get(b"Locked")?.as_array()?, &groups[..1]);
        let rules = config.get(b"AS")?.as_array()?;
        assert_eq!(rules.len(), 2);
        for (rule, group) in rules.iter().zip(groups) {
            let name = pdf
                .get_dictionary(group.as_reference()?)?
                .get(b"Name")?
                .as_str()?;
            assert_eq!(name, b"first");
            assert_eq!(
                rule.as_dict()?.get(b"OCGs")?.as_array()?,
                std::slice::from_ref(group)
            );
        }
        #[cfg(target_vendor = "apple")]
        {
            let exported = Document::local_pdf(out.bytes)?;
            assert_eq!(exported.render(0, 100)?.get_pixel(50, 50).0, [255; 4]);
            assert_eq!(
                exported.render(1, 100)?.get_pixel(50, 50).0,
                [0, 0, 255, 255]
            );
        }
        Ok(())
    }

    #[test]
    fn individual_pdf_layers_are_scoped_to_each_zip_entry() -> Result<()> {
        let doc = layered(false, false)?;
        let out = doc.export(Format::PdfZip, &[0, 1], "Layers", |_, _| Ok(()))?;
        let mut archive = ZipArchive::new(Cursor::new(out.bytes))?;
        for i in 0..2 {
            let mut bytes = Vec::new();
            archive.by_index(i)?.read_to_end(&mut bytes)?;
            let pdf = Pdf::load_mem(&bytes)?;
            let props = pdf.catalog()?.get_deref(b"OCProperties", &pdf)?.as_dict()?;
            assert_eq!(props.get(b"OCGs")?.as_array()?.len(), 1);
            let config = props.get(b"D")?.as_dict()?;
            assert_eq!(config.get(b"OFF")?.as_array()?.len(), 1 - i);
            assert!(config.get(b"RBGroups")?.as_array()?.is_empty());
            assert!(pdf.get_page_annotations(pdf.get_pages()[&1])?.is_empty());
        }
        Ok(())
    }

    #[test]
    fn layer_switches_are_scoped_to_their_selection_and_source() -> Result<()> {
        // Each page uses one layer. The first page switches to the second
        // layer only when the second page is part of the same export.
        let first = layered(true, false)?;
        let second = Document::local_pdf(first.original().unwrap().to_vec())?;
        let plan = [
            (&first, 0),
            (&second, 0),
            (&first, 1),
            (&second, 1),
            (&first, 0),
        ]
        .map(|(doc, index)| OutputPage {
            doc,
            index,
            crop: [0.; 4],
            note: None,
        });
        let out = assemble(&plan, |_, _| Ok(()))?;
        let pdf = Pdf::load_mem(&out.bytes)?;
        let properties = pdf.catalog()?.get(b"OCProperties")?.as_dict()?;
        assert_eq!(properties.get(b"OCGs")?.as_array()?.len(), 4);
        let defaults = properties.get(b"D")?.as_dict()?;
        let radio = defaults.get(b"RBGroups")?.as_array()?;
        assert_eq!(radio.len(), 2);
        let off = defaults.get(b"OFF")?.as_array()?;
        assert_eq!(off.len(), 2);
        assert_ne!(off[0], off[1]);
        let pages = pdf.get_pages();
        for (page, copy) in [(1, 0), (2, 1), (5, 0)] {
            let links = pdf.get_page_annotations(pages[&page])?;
            assert_eq!(links.len(), 1);
            let action = links[0].get(b"A")?.as_dict()?;
            assert_eq!(action.get(b"S")?.as_name()?, b"SetOCGState");
            assert!(action.get(b"PreserveRB")?.as_bool()?);
            assert!(!action.has(b"Next"));
            let state = action.get(b"State")?.as_array()?;
            assert_eq!(state[0].as_name()?, b"ON");
            assert_eq!(state[1], off[copy]);
            assert_eq!(radio[copy].as_array()?[1], state[1]);
        }

        Ok(())
    }

    #[test]
    fn previews_keep_plain_and_visible_ink_and_warn_about_uncertain_ink() -> Result<()> {
        for first_on in [false, true] {
            let doc = layered(first_on, true)?;
            for (index, shown) in [first_on, !first_on].into_iter().enumerate() {
                let markup = &doc.pages[index].markup;
                assert_eq!(markup.svg.matches("<path ").count(), 1 + usize::from(shown));
                assert_eq!(markup.incomplete, index == 1);
                #[cfg(target_vendor = "apple")]
                {
                    let image = doc.render(index, 100)?;
                    let black = |y| image.get_pixel(50, y).0 == [0, 0, 0, 255];
                    assert!(black(25), "plain annotation");
                    assert_eq!(black(50), shown, "layered annotation");
                    assert!(!black(75), "uncertain annotation");
                }
            }
        }
        Ok(())
    }

    #[test]
    fn layered_annotations_are_never_flattened_unconditionally() -> Result<()> {
        let doc = layered(false, true)?;
        let error = doc
            .export(Format::Pdf, &[0], "Layers", |_, _| Ok(()))
            .err()
            .unwrap();
        assert!(error.to_string().contains("layered PDF annotations"));
        assert!(
            doc.export(Format::OriginalPdf, &[], "Layers", |_, _| Ok(()))
                .is_ok()
        );
        Ok(())
    }

    #[test]
    fn plain_sheets_reuse_their_own_documents_template_only() -> Result<()> {
        let notebook = || {
            Document::open(
                "n",
                BTreeMap::from([
                    (
                        "n.content".into(),
                        br#"{"pages":["a","b","c","d"]}"#.to_vec(),
                    ),
                    (
                        "n.pagedata".into(),
                        "\u{feff}P Grid small\nBlank\nP Grid small\nP Grid small\n"
                            .as_bytes()
                            .to_vec(),
                    ),
                ]),
            )
        };
        let mut doc = notebook()?;
        let other = notebook()?;
        doc.pages[3].markup.svg = r#"<rect width="12" height="12" fill="red"/>"#.into();
        let page = |index| OutputPage {
            doc: &doc,
            index,
            crop: [0.; 4],
            note: None,
        };
        let pages = [
            page(0),
            page(1),
            page(2),
            page(3),
            OutputPage {
                doc: &other,
                ..page(0)
            },
            OutputPage {
                crop: [10., 0., 0., 0.],
                ..page(3)
            },
        ];
        let out = assemble(&pages, |_, _| Ok(()))?;
        assert!(out.warnings.is_empty());
        let pdf = Pdf::load_mem(&out.bytes)?;
        let mut forms = Vec::new();
        for id in pdf.page_iter() {
            let resources = pdf.get_dictionary(id)?.get(b"Resources")?.as_dict()?;
            let objects = resources.get(b"XObject")?.as_dict()?;
            forms.push(objects.get(b"Ink")?.as_reference()?);
        }
        assert_eq!(forms.len(), pages.len());
        assert_eq!(forms[0], forms[2]);
        assert_ne!(forms[0], forms[1]);
        assert_ne!(forms[0], forms[3]);
        assert_ne!(forms[0], forms[4]);
        assert_eq!(forms[3], forms[5]);
        Ok(())
    }
}
