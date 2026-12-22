//! On-demand text for the displayed sheets, independent of raster and export caches.
mod base_fonts;
mod layout;
#[cfg(test)]
mod tests;

use super::{Document, PT, Page, capture, pdf::PageBox};
use anyhow::{Context, Result, ensure};
use kurbo::{Affine, Rect};
use lopdf::{
    Dictionary, Document as Pdf, LoadOptions, Object, ObjectId, content::Content, dictionary,
};
use rmapi::files::page::blocks::{BlockBody, NodeItem, SceneNode};

const PAGE_TEXT_BYTES: usize = 512 << 10;
const PDF_CONTENT_BYTES: usize = 2 << 20;

impl Document {
    /// Visit searchable text in notebook order, at most once per nonempty page.
    /// PDF extraction is best effort. Skipped content and limits return false.
    /// Callback errors stop the scan. Handwriting and images are not transcribed.
    pub fn visit_page_text(
        &self,
        check: impl FnMut() -> Result<()>,
        mut visit: impl FnMut(usize, &str) -> Result<()>,
    ) -> Result<bool> {
        self.visit_page_text_with_boxes(check, |page, text, _| visit(page, text))
    }

    /// The nth rectangle belongs to the nth whitespace-delimited PDF word.
    /// Positioned PDF text is one line, with double spaces across omitted
    /// words. Any native text follows on a new line.
    /// Coordinates are fractions of the entire sheet, [left, top, width, height].
    /// Missing geometry and native typed notes remain searchable without boxes.
    pub fn visit_page_text_with_boxes(
        &self,
        mut check: impl FnMut() -> Result<()>,
        mut visit: impl FnMut(usize, &str, &[[f32; 4]]) -> Result<()>,
    ) -> Result<bool> {
        check()?;
        let mut complete = self.preview_error.is_none();
        let mut pdf = self
            .original()
            .filter(|_| {
                self.pages
                    .iter()
                    .any(|p| p.issue.is_none() && p.visible_source().is_some())
            })
            .and_then(|bytes| PdfText::open(bytes).ok());
        let mut text = String::new();
        let mut boxes = Vec::new();
        for (index, page) in self.pages.iter().enumerate() {
            check()?;
            if page.issue.is_some() {
                complete = false;
                continue;
            }
            text.clear();
            boxes.clear();
            if let Some(source) = page.visible_source() {
                complete &= pdf.as_mut().is_some_and(|reader| {
                    reader
                        .read(source, page, &mut text, &mut boxes)
                        .unwrap_or(false)
                });
            }
            if let Some(name) = &page.scene {
                check()?;
                complete &= self
                    .files
                    .get(name)
                    .is_some_and(|data| native(data, &mut text).is_ok());
            }
            let contents = text.trim();
            if !contents.is_empty() {
                check()?;
                visit(index, contents, &boxes)?;
            }
        }
        check()?;
        Ok(complete)
    }
}

struct PdfText {
    pdf: Pdf,
    root: ObjectId,
    leaf: ObjectId,
    pages: Vec<ObjectId>,
}

impl PdfText {
    fn open(bytes: &[u8]) -> Result<Self> {
        let mut options = LoadOptions::with_max_decompressed_size(16 << 20);
        // Large illustrated PDFs would otherwise retain another copy of
        // every bitmap until the last page has been searched.
        if bytes.len() > 4 << 20 {
            options.filter = Some(|id, object| {
                if let Object::Stream(stream) = object
                    && stream.dict.get(b"Subtype").and_then(Object::as_name).ok() == Some(b"Image")
                {
                    stream.set_content(Vec::new());
                }
                Some((id, object.clone()))
            });
        }
        let mut pdf = Pdf::load_mem_with_options(bytes, options)?;
        ensure!(
            !pdf.is_encrypted() && pdf.objects.len() <= 1_000_000,
            "Unsupported PDF"
        );
        let catalog = pdf.catalog()?;
        // lopdf does not evaluate optional content visibility.
        ensure!(!catalog.has(b"OCProperties"), "PDF uses optional layers");
        let root = catalog.get(b"Pages")?.as_reference()?;
        let pages: Vec<_> = pdf.page_iter().take(20_001).collect();
        ensure!((1..=20_000).contains(&pages.len()), "Invalid page count");
        let leaf = pdf.try_new_object_id()?;
        Ok(Self {
            pdf,
            root,
            leaf,
            pages,
        })
    }

    fn read(
        &mut self,
        index: usize,
        sheet: &Page,
        text: &mut String,
        boxes: &mut Vec<[f32; 4]>,
    ) -> Result<bool> {
        let id = *self.pages.get(index).context("Invalid PDF page")?;
        let paper = self.paper(id)?;
        let mut data = self
            .pdf
            .get_page_content_with_limit(id, PDF_CONTENT_BYTES)?;
        let (page, mut complete, wrapper, bounds) = if data.len() <= 1024
            && data.starts_with(b"q ")
            && data.windows(12).any(|v| v == b"/Original Do")
        {
            self.original(id, paper.bounds, &mut data)?
        } else {
            (id, true, Affine::IDENTITY, paper.bounds)
        };
        complete &= self.preflight(page, &data)?;
        // Match Raster::background, including rotation, top-left origin and
        // any extra paper the tablet has added around the original PDF.
        let geo = &sheet.geometry;
        let sx = PT / sheet.width;
        let sy = PT / sheet.height;
        let placement = Affine::new([
            geo.base.0 * sx,
            0.,
            0.,
            -geo.base.1 * sy,
            geo.left * sx,
            (geo.top + geo.base.1) * sy,
        ]) * paper.placement(Rect::new(0., 0., 1., 1.))
            * wrapper;
        if layout::read(&self.pdf, page, &data, bounds, placement, text, boxes).is_ok() {
            return Ok(complete);
        }

        // lopdf rebuilds its full page map on every extraction. Give this
        // private parser one leaf at a time, retaining its original Parent
        // chain for inherited fonts. The source bytes are never changed.
        self.pdf
            .get_dictionary_mut(self.root)?
            .set("Kids", vec![Object::Reference(page)]);
        for part in self
            .pdf
            .extract_text_chunks_with_limit(&[1], PDF_CONTENT_BYTES)
        {
            match part {
                Ok(run) => append(text, &run)?,
                Err(_) => complete = false,
            }
        }
        Ok(complete)
    }

    // lopdf extracts runs without positions, so it cannot filter out text
    // beyond an explicit crop. The MediaBox may belong to a page ancestor.
    fn paper(&self, id: ObjectId) -> Result<PageBox> {
        let visible = PageBox::read(&self.pdf, id)?;
        let mut page = self.pdf.get_dictionary(id)?;
        for _ in 0..64 {
            if let Ok(media) = page.get_deref(b"MediaBox", &self.pdf) {
                let [l, b, r, t] = numbers(media.as_array()?)?;
                ensure!(
                    visible.bounds == Rect::new(l, b, r, t).abs(),
                    "Cropped PDF sheet"
                );
                return Ok(visible);
            }
            page = page.get_deref(b"Parent", &self.pdf)?.as_dict()?;
        }
        anyhow::bail!("No page geometry")
    }

    // Match only pdf::draw's whole-page wrapper. Split/cropped exports
    // translate the sheet or place part of the original outside the paper.
    fn original(
        &mut self,
        id: ObjectId,
        paper: Rect,
        data: &mut Vec<u8>,
    ) -> Result<(ObjectId, bool, Affine, Rect)> {
        let ops = Content::decode(data)?.operations;
        let names: Vec<_> = ops.iter().map(|op| op.operator.as_str()).collect();
        ensure!(
            matches!(
                names.as_slice(),
                ["q", "cm", "Do", "Q"] | ["q", "cm", "Do", "Q", "q", "cm", "Do", "Q"]
            ) && matches!(ops[2].operands.as_slice(), [Object::Name(n)] if n == b"Original")
                && (ops.len() == 4
                    || matches!(ops[6].operands.as_slice(), [Object::Name(n)] if n == b"Ink")),
            "Unsupported page wrapper"
        );
        let objects = self
            .resources(id)?
            .get_deref(b"XObject", &self.pdf)?
            .as_dict()?;
        let source = objects.get(b"Original")?.as_reference()?;
        let form = self.pdf.get_object(source)?.as_stream()?;
        let dict = &form.dict;
        ensure!(
            dict.get(b"Subtype")?.as_name()? == b"Form"
                && !dict.has(b"Matrix")
                && !dict.has(b"OC")
                && !dict.has(b"Ref"),
            "Unsupported page form"
        );
        let transform = Affine::new(numbers(&ops[1].operands)?);
        let [l, b, r, t] = numbers(dict.get(b"BBox")?.as_array()?)?;
        let bounds = Rect::new(l, b, r, t);
        let dest = transform.transform_rect_bbox(bounds);
        ensure!(
            l < r
                && b < t
                && transform.determinant() > 0.
                && dest.is_finite()
                && paper.inset(0.0001).contains_rect(dest),
            "Cropped page form"
        );

        // Reuse a parentless leaf so lopdf sees only this form's own fonts.
        let resources = dict.get(b"Resources")?.clone();
        *data = form.get_plain_content_with_limit(PDF_CONTENT_BYTES - data.len())?;
        self.pdf.objects.insert(
            self.leaf,
            dictionary! {"Type"=>"Page","Contents"=>source,"Resources"=>resources}.into(),
        );
        Ok((self.leaf, ops.len() == 4, transform, bounds))
    }

    fn resources(&self, page: ObjectId) -> Result<&Dictionary> {
        let (direct, ids) = self.pdf.get_page_resources(page)?;
        match (direct, ids.first()) {
            (Some(d), _) => Ok(d),
            (_, Some(id)) => Ok(self.pdf.get_dictionary(*id)?),
            _ => anyhow::bail!("Missing resources"),
        }
    }

    fn preflight(&self, page: ObjectId, data: &[u8]) -> Result<bool> {
        if page != self.leaf
            && !data.contains(&b'W')
            && !data
                .windows(2)
                .any(|pair| matches!(pair, b"Do" | b"Tr" | b"BD" | b"gs"))
        {
            return Ok(true);
        }
        let resources = self.resources(page).ok();
        // A clip or mask can apply just to artwork inside a saved graphics state.
        // Reject only if it is still active when the stream actually draws text.
        let mut hidden = 0usize;
        let mut complete = true;
        for operation in Content::decode_iter(data) {
            let op = operation?;
            let name = op.operands.first().and_then(|v| v.as_name().ok());
            let lookup = |key: &[u8]| -> Result<_> {
                let group = resources
                    .context("Missing resources")?
                    .get_deref(key, &self.pdf)?
                    .as_dict()?;
                Ok(group.get_deref(name.context("Missing resource name")?, &self.pdf)?)
            };
            match op.operator.as_str() {
                "Do" => {
                    let image = lookup(b"XObject")?.as_stream()?;
                    complete &= image.dict.get(b"Subtype")?.as_name()? == b"Image";
                }
                "q" if hidden > 0 => hidden += 1,
                "Q" if hidden > 0 => hidden -= 1,
                "W" | "W*" => hidden = hidden.max(1),
                "gs" => {
                    let dict = lookup(b"ExtGState")?.as_dict()?;
                    let alpha = |key: &[u8]| {
                        dict.get_deref(key, &self.pdf)
                            .and_then(Object::as_float_f64)
                            .unwrap_or(1.)
                    };
                    if dict.has(b"SMask") || alpha(b"ca") <= 0. || alpha(b"CA") <= 0. {
                        hidden = hidden.max(1);
                    }
                }
                "Tf" => complete &= lookup(b"Font").is_ok(),
                "Tj" | "TJ" | "'" | "\"" if hidden > 0 => anyhow::bail!("Clipped text"),
                "Tr" if !matches!(op.operands.as_slice(), [Object::Integer(0..=2)]) => {
                    anyhow::bail!("Hidden text")
                }
                "BDC" if name == Some(b"OC") => {
                    anyhow::bail!("Optional layer")
                }
                _ => {}
            }
        }
        Ok(complete)
    }
}

fn numbers<const N: usize>(values: &[Object]) -> Result<[f64; N]> {
    let mut nums = [0.; N];
    ensure!(values.len() == N, "Invalid PDF geometry");
    for (num, value) in nums.iter_mut().zip(values) {
        *num = value.as_float_f64()?;
    }
    Ok(nums)
}

fn append(text: &mut String, run: &str) -> Result<()> {
    let end = run.floor_char_boundary(PAGE_TEXT_BYTES - text.len());
    text.push_str(&run[..end]);
    ensure!(end == run.len(), "Page text truncated");
    Ok(())
}

fn native(data: &[u8], text: &mut String) -> Result<()> {
    if !data.starts_with(b"reMarkable .lines file, version=6") {
        return Ok(());
    }
    let blocks = capture::decode(data)?;
    let mut has_text = false;
    for block in &blocks.blocks {
        match &block.body {
            BlockBody::RootText(_) | BlockBody::Highlight(_) => has_text = true,
            BlockBody::Unparsed(v) if matches!(v.block_type, 3 | 7) => {
                anyhow::bail!("Unreadable text block")
            }
            _ => {}
        }
    }
    if !has_text {
        return Ok(());
    }
    // Resolve edits and tombstones before using any text from the file.
    let scene = blocks.resolve()?;
    let pdf_len = text.len();
    if let Some(typed) = scene.text {
        for paragraph in typed.paragraphs {
            append(text, "\n")?;
            append(text, &paragraph.text)?;
        }
    }
    if scene.root_document_visible != Some(false) {
        highlights(&scene.root, pdf_len, text)?;
    }
    Ok(())
}

fn highlights(node: &SceneNode<'_>, pdf_len: usize, text: &mut String) -> Result<()> {
    if node.visible == Some(false) {
        return Ok(());
    }
    for item in &node.items {
        match item {
            NodeItem::Node(child) => highlights(child, pdf_len, text)?,
            NodeItem::Highlight { highlight, .. } => {
                let fragment = highlight.text.text.trim();
                if !fragment.is_empty() && !text[..pdf_len].contains(fragment) {
                    append(text, "\n")?;
                    append(text, fragment)?;
                }
            }
            _ => {}
        }
    }
    Ok(())
}
