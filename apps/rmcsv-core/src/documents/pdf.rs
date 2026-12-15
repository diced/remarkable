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
    collections::{BTreeMap, HashMap},
    fmt::Write,
};

struct Source {
    pages: Vec<ObjectId>,
    links: links::Links,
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
    check()?;
    dst.max_id = src.max_id;
    dst.objects.extend(src.objects);
    Ok(Source { pages, links })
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

struct Builder<'a> {
    pdf: Pdf,
    root: ObjectId,
    slots: Vec<ObjectId>,
    sources: Vec<Source>,
    // Each import has its own sheets, but imports with exactly the same
    // source files can share PDF objects and resolve links across copies.
    inputs: BTreeMap<&'a super::Files, usize>,
    documents: HashMap<*const Document, usize>,
    originals: HashMap<ObjectId, Form>,
    artwork: HashMap<*const Page, (ObjectId, Affine)>,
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
                    self.sources.push(import(&mut self.pdf, bytes, check)?);
                    new.insert(index);
                    index
                }
            };
            entry.insert(index);
        }
        Ok(())
    }

    fn page(
        &mut self,
        item: &OutputPage<'_>,
        p: &Page,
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
        // Split and duplicate sheets share their uncropped artwork. Everything
        // from the pen geometry to the alpha mask is identical for both halves.
        let key = std::ptr::from_ref(p);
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
        item: &OutputPage<'_>,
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
        for source in &mut self.sources {
            source.links.bind(&mut self.pdf, check)?;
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
            std::mem::take(&mut builder.warnings),
            writer,
            progress,
            check,
        )
    }
}

fn finish(
    mut pdf: Pdf,
    warnings: Vec<String>,
    mut writer: &mut dyn std::io::Write,
    mut progress: impl FnMut() -> Result<()>,
    check: &mut Check<'_>,
) -> Result<ExportInfo> {
    // Large PDFs can spend longer finalizing than placing the pages.
    progress()?;
    check()?;
    pdf.prune_objects();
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
