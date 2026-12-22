//! Native notebook pages. All indices in this module are zero-based.
#[cfg(test)]
mod cancellation;
mod capture;
mod export;
mod ink;
mod layers;
mod markup;
mod output;
mod paper;
mod pdf;
mod preview;
#[cfg(target_vendor = "apple")]
mod quartz;
#[cfg(target_vendor = "apple")]
use quartz as backend;
#[cfg(windows)]
mod winmeta;
#[cfg(windows)]
use winmeta as backend;
mod scene;
mod text;
#[cfg(windows)]
mod winpath;
#[cfg(windows)]
mod winrender;

use anyhow::{Context, Result, ensure};
use image::RgbaImage;
use resvg::{tiny_skia, usvg};
use serde_json::Value;
use std::{
    collections::{BTreeMap, HashMap},
    sync::{Arc, OnceLock},
};

pub use export::{Export, ExportInfo, Format, OutputPage, Paper};
pub use pdf::{assemble, assemble_to, assemble_to_checked};
pub use preview::PreviewCache;
#[cfg(any(target_os = "macos", windows))]
pub use scene::handwriting::InkTile;

/// PDF points per native page unit, matching the tablet's physical ink scale.
const PT: f64 = 0.317180616;
type Files = BTreeMap<String, Vec<u8>>;
type Check<'a> = dyn FnMut() -> Result<()> + 'a;

pub struct Document {
    pub pages: Vec<Page>,
    pub initial: Option<usize>,
    pub preview_error: Option<String>,
    /// Earlier handwriting records can use different page numbers for this book.
    pub ink_order_v2: bool,
    files: Files,
    templates: paper::Templates,
    id: String,
    pending_archive: Option<Vec<u8>>,
    #[cfg(windows)]
    native_pdf: OnceLock<winrender::NativePdf>,
    #[cfg(windows)]
    opening_pdf: std::sync::Mutex<()>,
}

pub struct Page {
    pub id: String,
    pub width: f64,
    pub height: f64,
    pub annotated: bool,
    markup: markup::Markup,
    template: String,
    scene: Option<String>,
    source: Option<usize>,
    issue: Option<String>,
    // The tablet can grow a sheet beyond the PDF or notebook paper on any side.
    geometry: scene::Geometry,
}

fn value(v: &Value) -> &Value {
    v.get("value").unwrap_or(v)
}
// Match the tablet projection and web reader for both legacy markers and
// timestamped cPages fields. Empty containers are not tombstones.
fn deleted(marker: &Value) -> bool {
    match value(marker) {
        Value::Null => false,
        Value::Bool(flag) => *flag,
        Value::Number(n) => n.as_f64() != Some(0.),
        Value::String(s) => !s.is_empty(),
        Value::Array(a) => !a.is_empty(),
        Value::Object(m) => !m.is_empty(),
    }
}
fn number(v: &Value) -> Option<usize> {
    usize::try_from(value(v).as_u64()?).ok()
}
// A missing or negative-one redirect is an inserted notebook sheet. Never
// substitute the next available PDF page for an invalid redirect.
fn redirect(v: &Value) -> Result<Option<usize>> {
    let v = value(v);
    if v.is_null() || v.as_i64() == Some(-1) {
        Ok(None)
    } else {
        Ok(Some(number(v).context("Invalid PDF page reference")?))
    }
}
fn page_id(v: &Value) -> Option<String> {
    let v = value(v);
    let s = if v.is_number() {
        number(v)?.to_string()
    } else {
        value(v).as_str()?.to_owned()
    };
    (!s.is_empty()
        && s.len() <= 120
        && s.bytes()
            .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_'))
    .then_some(s)
}

impl Document {
    pub fn local_pdf(bytes: Vec<u8>) -> Result<Self> {
        Self::local_pdf_checked(bytes, || Ok(()))
    }

    /// Check cancellation while indexing pages of a local PDF.
    pub fn local_pdf_checked(bytes: Vec<u8>, check: impl FnMut() -> Result<()>) -> Result<Self> {
        Self::load(
            "local",
            BTreeMap::from([("local.pdf".into(), bytes)]),
            false,
            None,
            check,
        )
    }

    pub fn open(id: &str, files: Files) -> Result<Self> {
        Self::load(id, files, false, None, || Ok(()))
    }

    /// A failed preview must not lock the user out of the original file.
    /// Editing and rendered exports still require valid, fully loaded pages.
    pub fn open_for_reading(id: &str, files: Files) -> Result<Self> {
        Self::open_for_reading_checked(id, files, || Ok(()))
    }

    /// A failed cancellation check aborts the open, even if an original
    /// would otherwise be available as a fallback for a damaged preview.
    pub fn open_for_reading_checked(
        id: &str,
        files: Files,
        check: impl FnMut() -> Result<()>,
    ) -> Result<Self> {
        Self::load(id, files, true, None, check)
    }

    /// A draft retains both a pending archive and its expanded members.
    pub fn open_for_editing_checked(
        id: &str,
        files: Files,
        limit: usize,
        check: impl FnMut() -> Result<()>,
    ) -> Result<Self> {
        let room = files
            .values()
            .try_fold(limit, |bytes, member| bytes.checked_sub(member.capacity()))
            .context("Choose up to 256 MiB of source files per draft.")?;
        Self::load(id, files, false, Some(room), check)
    }

    fn load(
        id: &str,
        mut files: Files,
        allow_original: bool,
        expansion_limit: Option<usize>,
        mut check: impl FnMut() -> Result<()>,
    ) -> Result<Self> {
        check()?;
        let pending_archive = files.remove(&format!("{id}.rmdoc"));
        let mut doc = Self {
            id: id.to_owned(),
            templates: paper::Templates::default(),
            files,
            pending_archive,
            pages: Vec::new(),
            initial: None,
            preview_error: None,
            ink_order_v2: false,
            #[cfg(windows)]
            native_pdf: OnceLock::new(),
            #[cfg(windows)]
            opening_pdf: std::sync::Mutex::new(()),
        };
        let mut interrupted = false;
        let loaded = doc.load_pages(expansion_limit, &mut || {
            check().inspect_err(|_| interrupted = true)
        });
        if let Err(error) = loaded {
            if interrupted
                || !allow_original
                || !(doc.has_original_pdf() || doc.has_epub() || doc.has_archive())
            {
                return Err(error);
            }
            doc.preview_error = Some(error.to_string());
        }
        check()?;
        Ok(doc)
    }

    fn load_pages(&mut self, expansion_limit: Option<usize>, check: &mut Check<'_>) -> Result<()> {
        // A pending upload can have a readable descriptor but a damaged member.
        // Keep its exact archive available for sharing even if expansion fails.
        if let Some(data) = &self.pending_archive {
            self.files.clear();
            (self.id, self.files) = match expansion_limit {
                Some(room) => export::unpack_with_limit(data, room, check),
                None => export::unpack(data, check),
            }?;
        }
        self.templates = paper::Templates::index(&self.files);
        check()?;
        let id = &self.id;
        let files = &self.files;
        let content: Value = files
            .get(&format!("{id}.content"))
            .map(|b| serde_json::from_slice(b.strip_prefix(b"\xef\xbb\xbf").unwrap_or(b)))
            .transpose()?
            .unwrap_or_default();
        check()?;
        // Inserted sheets and tombstones don't depend on the original. Cache
        // its open result, including a failure, for the pages that do.
        let original_data = files.get(&format!("{id}.pdf"));
        let expects_pdf = original_data.is_some()
            || matches!(value(&content["fileType"]).as_str(), Some("pdf" | "epub"))
            || files.contains_key(&format!("{id}.epub"));
        let opened_pdf = std::cell::OnceCell::new();
        let original = || {
            let bytes = original_data.context("Original PDF is unavailable")?;
            opened_pdf
                .get_or_init(|| backend::Pdf::open(bytes))
                .as_ref()
                .map_err(|error| anyhow::anyhow!("{error}"))
        };
        let mut scenes = BTreeMap::new();
        let prefix = format!("{id}/");
        for name in files
            .keys()
            .filter(|n| n.starts_with(&prefix) && n.ends_with(".rm"))
        {
            check()?;
            let stem = name
                .rsplit('/')
                .next()
                .unwrap_or_default()
                .trim_end_matches(".rm");
            ensure!(
                scenes.insert(stem, name).is_none(),
                "Ambiguous native page ID"
            )
        }
        let templates: Vec<_> = files
            .get(&format!("{id}.pagedata"))
            .and_then(|b| std::str::from_utf8(b).ok())
            .unwrap_or("")
            .trim_start_matches('\u{feff}')
            .lines()
            .collect();
        let landscape = value(&content["orientation"]) == "landscape";
        let default_size = if landscape {
            (1872., 1404.)
        } else {
            (1404., 1872.)
        };
        let device = (
            content["customZoomPageWidth"]
                .as_f64()
                .filter(|n| (1.0..=32768.).contains(n))
                .unwrap_or(default_size.0),
            content["customZoomPageHeight"]
                .as_f64()
                .filter(|n| (1.0..=131072.).contains(n))
                .unwrap_or(default_size.1),
        );
        let mut pages = Vec::new();
        // Bound cached PDF markup across the whole document.
        let mut markup_reader = None;
        let mut add = |id: String, source: Result<Option<usize>>, template: &str| -> Result<()> {
            ensure!(pages.len() < 20_000, "Too many pages");
            let scene = scenes
                .get(id.as_str())
                .filter(|s| !files[**s].is_empty())
                .map(|s| (*s).clone());
            // A damaged sheet must not prevent opening the rest of a notebook
            // or retrieving its unchanged native archive.
            let source_index = source.as_ref().ok().copied().flatten();
            let mut markup = markup::Markup::default();
            let measured = source.and_then(|source| {
                let base = if let Some(index) = source {
                    let pdf = original()?;
                    let reader =
                        markup_reader.get_or_insert_with(|| markup::Reader::new(pdf.catalog()));
                    let (w, h, marks) = pdf.inspect(index, reader)?;
                    markup = marks;
                    (w / PT, h / PT)
                } else {
                    device
                };
                scene::measure(
                    scene.as_ref().map(|name| files[name].as_slice()),
                    base,
                    source.is_some(),
                    landscape,
                )
            });
            let (geometry, issue) = match measured {
                Ok(g) => (g, None),
                Err(error) => (
                    scene::measure(None, device, false, landscape)?,
                    Some(error.to_string()),
                ),
            };
            let (width, height) = geometry.points(source_index.is_some());
            if !geometry.pdf_visible {
                markup = markup::Markup::default();
            }
            pages.push(Page {
                id,
                width,
                height,
                annotated: geometry.marked || !markup.svg.is_empty() || markup.incomplete,
                markup,
                scene,
                template: template.into(),
                source: source_index,
                issue,
                geometry,
            });
            Ok(())
        };

        // cPages independently orders live page IDs and assigns source PDF sheets.
        // An invalid authoritative list must not bring back older sheets
        // from a legacy list, the original PDF or orphaned scene files.
        let modern = match &content["cPages"]["pages"] {
            Value::Null => None,
            Value::Array(a) if a.is_empty() && expects_pdf => None,
            Value::Array(a) => Some(a),
            _ => anyhow::bail!("Invalid native page list"),
        };
        if let Some(rows) = modern {
            ensure!(rows.len() <= 100_000, "Too many native page records");
            let mut live = HashMap::new();
            // The web reader and shared OCR projection use UTF-16 string order.
            // UTF-8 compares identically until a supplementary character occurs.
            let compare = |a: &str, b: &str, supplementary: bool| {
                if supplementary {
                    a.encode_utf16().cmp(b.encode_utf16())
                } else {
                    a.cmp(b)
                }
            };
            let mut supplementary = false;
            for (i, row) in rows.iter().enumerate() {
                if i.is_multiple_of(128) {
                    check()?;
                }
                if deleted(&row["deleted"]) {
                    let marker = value(&row["deleted"]);
                    self.ink_order_v2 |= marker.is_string()
                        || marker.is_array()
                        || (marker.is_number() && marker.as_u64().is_none());
                    continue;
                }
                let key = page_id(&row["id"]).context("Invalid native page ID")?;
                let order = match value(&row["idx"]) {
                    Value::Null => "",
                    Value::String(s) => s.as_str(),
                    _ => anyhow::bail!("Invalid native page order"),
                };
                supplementary |= order.chars().any(|c| c.len_utf16() == 2);
                let item = live.entry(key).or_insert((order, i, row));
                if compare(order, item.0, supplementary).is_lt() {
                    *item = (order, i, row)
                }
            }
            self.ink_order_v2 |= supplementary;
            let mut ordered: Vec<_> = live.into_iter().collect();
            ordered.sort_unstable_by(|(_, (a, i, _)), (_, (b, j, _))| {
                compare(a, b, supplementary).then_with(|| i.cmp(j))
            });
            for (key, (_, _, row)) in ordered {
                check()?;
                add(
                    key,
                    redirect(&row["redir"]),
                    value(&row["template"]).as_str().unwrap_or(""),
                )?;
            }
        } else {
            // A malformed redirect table cannot safely imply page order.
            let entries = |key: &str| match &content[key] {
                Value::Null => Ok([].as_slice()),
                Value::Array(rows) => Ok(rows.as_slice()),
                _ => anyhow::bail!("Invalid native page list"),
            };
            let list = entries("pages")?;
            let map = entries("redirectionPageMap")?;
            let count = number(&content["pageCount"])
                .unwrap_or(0)
                .max(list.len())
                .max(map.len());
            // A short legacy map uses implicit PDF indices after its last
            // entry. Missing source bytes must not turn those pages into notes.
            let pdf_backed = expects_pdf || map.iter().any(|v| number(v).is_some());
            let fallback: Vec<_> = if count == 0 && !pdf_backed {
                scenes.keys().copied().collect()
            } else {
                Vec::new()
            };
            let n = if count == 0 && pdf_backed {
                original()?.len()
            } else {
                count.max(fallback.len())
            };
            ensure!(n <= 20_000, "Too many pages");
            for i in 0..n {
                // Keep checks outside add()'s per-page recovery boundary.
                check()?;
                let key = list
                    .get(i)
                    .and_then(page_id)
                    .or_else(|| fallback.get(i).map(|v| v.to_string()))
                    .unwrap_or_else(|| i.to_string());
                let src = match map.get(i) {
                    Some(v) => redirect(v),
                    None => Ok(pdf_backed.then_some(i)),
                };
                add(key, src, templates.get(i).copied().unwrap_or(""))?;
            }
        }
        let last = page_id(&content["cPages"]["lastOpened"]);
        let initial = pages
            .iter()
            .position(|p| Some(&p.id) == last.as_ref())
            .or_else(|| {
                let metadata: Value =
                    serde_json::from_slice(files.get(&format!("{id}.metadata"))?).ok()?;
                number(&metadata["lastOpenedPage"])
            })
            .or_else(|| number(&content["lastOpenedPage"]))
            .filter(|&i| i < pages.len());
        self.initial = initial;
        self.pages = pages;
        Ok(())
    }

    /// Memory reserved for source files and the original pending archive.
    pub fn source_bytes(&self) -> usize {
        self.files
            .values()
            .chain(&self.pending_archive)
            .map(Vec::capacity)
            .sum()
    }

    pub fn has_archive(&self) -> bool {
        self.pending_archive.is_some() || self.files.contains_key(&format!("{}.metadata", self.id))
    }
    pub fn has_original_pdf(&self) -> bool {
        self.original().is_some()
    }
    pub fn has_epub(&self) -> bool {
        self.files.contains_key(&format!("{}.epub", self.id))
    }
    fn original(&self) -> Option<&[u8]> {
        self.files
            .get(&format!("{}.pdf", self.id))
            .map(Vec::as_slice)
    }
    fn page(&self, index: usize) -> Result<&Page> {
        let page = self.pages.get(index).context("Unknown page")?;
        if let Some(issue) = &page.issue {
            anyhow::bail!("Page {} could not be opened. {issue}", index + 1);
        }
        Ok(page)
    }

    fn artwork(&self, p: &Page) -> Result<scene::Artwork> {
        scene::artwork(self, p, false)
    }

    fn renderer(&self) -> Rasterizer<'_> {
        Rasterizer {
            doc: self,
            #[cfg(target_vendor = "apple")]
            pdf: None,
        }
    }

    pub fn render(&self, index: usize, width: u32) -> Result<RgbaImage> {
        let p = self.page(index)?;
        Ok(self.renderer().paint(p, width)?.0)
    }

    /// Render a rectangle of a zoomed page without allocating the entire raster.
    /// Coordinates are pixels from the upper left of the requested full page.
    pub fn render_region(
        &self,
        index: usize,
        page_size: [u32; 2],
        region: [u32; 4],
    ) -> Result<RgbaImage> {
        let p = self.page(index)?;
        let mut raster = self.renderer();
        let (pix, bounds) = raster.region(p, page_size, region)?;
        Ok(raster.foreground(p, pix, bounds)?.0)
    }
}

struct Rasterizer<'a> {
    doc: &'a Document,
    // Quartz handles stay local to a worker. Windows uses the source's
    // agile PDF document with a separate page for each render.
    #[cfg(target_vendor = "apple")]
    pdf: Option<quartz::Pdf<'a>>,
}

impl Rasterizer<'_> {
    fn region(
        &mut self,
        p: &Page,
        page_size: [u32; 2],
        region: [u32; 4],
    ) -> Result<(tiny_skia::Pixmap, [f64; 4])> {
        let [w, h] = page_size;
        let [left, top, width, height] = region;
        ensure!(
            w.max(h) <= 1 << 20
                && width.max(height) <= 8192
                && width * height <= 16_000_000
                && width > 0
                && height > 0
                && width <= w
                && left <= w - width
                && height <= h
                && top <= h - height,
            "Invalid preview region"
        );
        let pix = tiny_skia::Pixmap::new(width, height).context("Unsupported preview size")?;
        let bounds = [-(left as f64), -(top as f64), w as f64, h as f64];
        Ok((self.background(p, pix, bounds)?, bounds))
    }

    fn surface(&mut self, p: &Page, width: u32) -> Result<tiny_skia::Pixmap> {
        let pix = p.canvas(width)?;
        let bounds = full_bounds(&pix);
        self.background(p, pix, bounds)
    }

    fn background(
        &mut self,
        p: &Page,
        mut pix: tiny_skia::Pixmap,
        [x, y, w, h]: [f64; 4],
    ) -> Result<tiny_skia::Pixmap> {
        pix.fill(tiny_skia::Color::WHITE);
        if let Some(index) = p.visible_source() {
            let geo = &p.geometry;
            let sx = w / p.width;
            let sy = h / p.height;
            let bounds = [
                x + geo.left * PT * sx,
                y + geo.top * PT * sy,
                geo.base.0 * PT * sx,
                geo.base.1 * PT * sy,
            ];
            // A zoomed tile can fall entirely on an extension of the sheet.
            // Leave it white for the ink pass without opening the source PDF.
            let [left, top, width, height] = bounds;
            if left + width <= 0.
                || top + height <= 0.
                || left >= f64::from(pix.width())
                || top >= f64::from(pix.height())
            {
                return Ok(pix);
            }
            #[cfg(windows)]
            self.doc.draw_pdf(index, &mut pix, bounds)?;
            #[cfg(target_vendor = "apple")]
            {
                let pdf = match self.pdf {
                    Some(ref pdf) => pdf,
                    None => self.pdf.insert(quartz::Pdf::open(
                        self.doc.original().context("Missing original")?,
                    )?),
                };
                pdf.draw(index, &mut pix, bounds)?;
            }
        }
        Ok(pix)
    }

    fn paint(&mut self, p: &Page, width: u32) -> Result<(RgbaImage, Vec<String>)> {
        let pix = self.surface(p, width)?;
        let bounds = full_bounds(&pix);
        self.foreground(p, pix, bounds)
    }

    fn foreground(
        &self,
        p: &Page,
        mut pix: tiny_skia::Pixmap,
        bounds: [f64; 4],
    ) -> Result<(RgbaImage, Vec<String>)> {
        let mut warnings = Vec::new();
        if p.needs_artwork() {
            let art = self.doc.artwork(p)?;
            draw_svg_in(&mut pix, &svg_tree(&art)?, bounds);
            warnings = art.warnings;
        }
        let image = RgbaImage::from_raw(pix.width(), pix.height(), pix.take())
            .context("Invalid rendered page")?;
        Ok((image, warnings))
    }
}
impl Page {
    fn needs_artwork(&self) -> bool {
        self.scene.is_some() || self.visible_source().is_none() || !self.markup.svg.is_empty()
    }

    /// Several high zoom levels can map to exactly the same raster. Make the
    /// cache key match the render limit, including for very long sheets.
    pub fn render_width(&self, requested: u32) -> u32 {
        requested.min((self.width * self.max_scale()).ceil().max(1.) as u32)
    }

    fn max_scale(&self) -> f64 {
        (8192. / self.width.max(self.height)).min((16_000_000. / (self.width * self.height)).sqrt())
    }

    fn canvas(&self, width: u32) -> Result<tiny_skia::Pixmap> {
        ensure!(width > 0, "Invalid render size");
        let scale = (width as f64 / self.width).min(self.max_scale());
        tiny_skia::Pixmap::new(
            (self.width * scale).round().max(1.) as u32,
            (self.height * scale).round().max(1.) as u32,
        )
        .context("Unsupported page dimensions")
    }

    fn visible_source(&self) -> Option<usize> {
        self.source.filter(|_| self.geometry.pdf_visible)
    }
}

fn full_bounds(pix: &tiny_skia::Pixmap) -> [f64; 4] {
    [0., 0., pix.width() as f64, pix.height() as f64]
}

fn draw_svg(pix: &mut tiny_skia::Pixmap, tree: &usvg::Tree) {
    draw_svg_in(pix, tree, full_bounds(pix));
}

fn draw_svg_in(pix: &mut tiny_skia::Pixmap, tree: &usvg::Tree, [x, y, w, h]: [f64; 4]) {
    let transform = tiny_skia::Transform::from_scale(
        w as f32 / tree.size().width(),
        h as f32 / tree.size().height(),
    )
    .post_translate(x as f32, y as f32);
    if w > f64::from(pix.width()) || h > f64::from(pix.height()) {
        layers::render(pix, tree, transform);
    } else {
        // Preserve the full-page compositor for exports and normal previews.
        resvg::render(tree, transform, &mut pix.as_mut());
    }
}

#[cfg(target_os = "ios")]
static FONT_FILES: OnceLock<Vec<String>> = OnceLock::new();

/// Core Text resolves installed fonts without scanning system directories.
#[cfg(target_os = "ios")]
pub fn register_fonts(paths: Vec<String>) {
    let _ = FONT_FILES.set(paths);
}

fn fonts() -> Arc<usvg::fontdb::Database> {
    static FONTS: OnceLock<Arc<usvg::fontdb::Database>> = OnceLock::new();
    FONTS
        .get_or_init(|| {
            let mut db = usvg::fontdb::Database::new();
            #[cfg(not(target_os = "ios"))]
            db.load_system_fonts();
            #[cfg(target_os = "ios")]
            for path in FONT_FILES.get().into_iter().flatten() {
                let _ = db.load_font_file(path);
            }
            #[cfg(target_vendor = "apple")]
            db.set_sans_serif_family("Helvetica Neue");
            #[cfg(windows)]
            db.set_sans_serif_family("Segoe UI");
            db.set_serif_family("Georgia");
            Arc::new(db)
        })
        .clone()
}

fn svg_tree(art: &scene::Artwork) -> Result<usvg::Tree> {
    let svg = &art.svg;
    let mut opts = usvg::Options::default();
    opts.image_href_resolver.resolve_string = Box::new(|path, _| art.images.resolve(path));
    if svg.contains("<text ") {
        opts.fontdb = fonts();
    }
    Ok(usvg::Tree::from_str(svg, &opts)?)
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::{Cursor, Read, Write};
    use zip::{CompressionMethod, ZipWriter, write::SimpleFileOptions};

    #[test]
    fn handwriting_versions_follow_the_live_sheet_order() -> Result<()> {
        let book = |rows: &str| {
            let content = format!(r#"{{"cPages":{{"pages":[{rows}]}}}}"#);
            Document::open(
                "n",
                Files::from([("n.content".into(), content.into_bytes())]),
            )
        };
        for marker in ["true", "1", "42", r#"{"author":1}"#] {
            let doc = book(&format!(
                r#"{{"id":"gone","deleted":{marker}}},{{"id":"live"}}"#
            ))?;
            assert!(!doc.ink_order_v2);
            assert_eq!(doc.pages.len(), 1);
        }
        for marker in [r#""1""#, "[0]", "-1", "1.0", "0.5", r#"{"value":"x"}"#] {
            let doc = book(&format!(
                r#"{{"id":"gone","deleted":{marker}}},{{"id":"live"}}"#
            ))?;
            assert!(doc.ink_order_v2);
            assert_eq!(doc.pages.len(), 1);
            assert_eq!(doc.pages[0].id, "live");
        }
        let doc = book(
            r#"{"id":"last","idx":"\ue000"},{"id":"first","idx":"\ue001"},
            {"id":"middle","idx":"\ud801\udc00"},{"id":"first","idx":"\ud800\udc00"}"#,
        )?;
        assert!(doc.ink_order_v2);
        let ids: Vec<_> = doc.pages.iter().map(|p| p.id.as_str()).collect();
        assert_eq!(ids, ["first", "middle", "last"]);
        Ok(())
    }

    #[test]
    fn only_live_native_sheets_reach_the_export() -> Result<()> {
        let content = br#"{"pages":["stale"],"cPages":{"pages":[
            {"id":"one","deleted":{"value":-1}}, {"id":"two","deleted":"1"},
            {"id":"three","deleted":[0]}, {"id":"four","deleted":0.5},
            {"id":"five","deleted":true},{"id":"six","deleted":{"a":1}},
            {"id":"b","idx":{"value":"2"},"deleted":{"value":{}}},
            {"id":"a","idx":{"value":"1"},"deleted":[]},
            {"id":"c","idx":"3","deleted":""},
            {"id":"d","idx":"4","deleted":{"value":0}}
        ]}}"#;
        let bytes = [b"\xef\xbb\xbf".as_slice(), content].concat();
        let doc = Document::open("n", Files::from([("n.content".into(), bytes)]))?;
        let ids: Vec<_> = doc.pages.iter().map(|p| p.id.as_str()).collect();
        assert_eq!(ids, ["a", "b", "c", "d"]);
        let pages: Vec<_> = (0..doc.pages.len()).collect();
        let out = doc.export(Format::Pdf, &pages, "Test", |_, _| Ok(()))?;
        assert_eq!(
            lopdf::Document::load_mem(&out.bytes)?.page_iter().count(),
            4
        );
        Ok(())
    }

    #[test]
    fn broken_modern_lists_never_fall_back_to_stale_pages() {
        for rows in [r#"{}"#, r#"[{"id":"b","idx":false}]"#] {
            let json = format!(r#"{{"pages":["stale"],"cPages":{{"pages":{rows}}}}}"#);
            let files = Files::from([("n.content".into(), json.into_bytes())]);
            assert!(Document::open("n", files).is_err());
        }
    }

    fn pdf_members(content: &[u8], damaged: bool) -> Files {
        let mut files = Files::from([
            ("n.content".into(), content.to_vec()),
            ("n.metadata".into(), b"{}".to_vec()),
        ]);
        if damaged {
            files.insert("n.pdf".into(), b"unreadable original".to_vec());
        }
        files
    }

    #[test]
    fn insert_only_and_deleted_lists_ignore_unreadable_originals() -> Result<()> {
        let content = br#"{"fileType":"pdf","pages":["obsolete"],"pageCount":4,"cPages":{"pages":[
            {"id":"deleted","redir":0,"deleted":{"value":true}},
            {"id":"note","redir":{"value":-1},"template":"P Grid small"}
        ]}}"#;
        for damaged in [false, true] {
            let doc = Document::open_for_reading("n", pdf_members(content, damaged))?;
            assert!(doc.preview_error.is_none());
            assert_eq!(doc.pages.len(), 1);
            assert_eq!(doc.pages[0].id, "note");
            assert!(doc.render(0, 256)?.pixels().any(|p| p.0[0] < 255));
            let export = doc.export(Format::Pdf, &[0], "Notes", |_, _| Ok(()))?;
            let copied = Document::local_pdf(export.bytes)?;
            assert_eq!(copied.pages.len(), 1);
            assert!(copied.render(0, 256)?.pixels().any(|p| p.0[0] < 255));
            let removed = br#"{"fileType":"pdf","pages":["stale"],"cPages":{"pages":[
                {"id":"deleted","redir":0,"deleted":true}
            ]}}"#;
            let empty = Document::open_for_reading("n", pdf_members(removed, damaged))?;
            assert!(empty.pages.is_empty() && empty.preview_error.is_none());
            assert!(
                empty
                    .export(Format::Pdf, &[0], "Gone", |_, _| Ok(()))
                    .is_err()
            );
        }
        Ok(())
    }

    #[test]
    fn missing_or_damaged_pdf_pages_fail_without_blocking_selected_inserts() -> Result<()> {
        let modern = br#"{"fileType":"pdf","cPages":{"pages":[
            {"id":"note","idx":"2"},{"id":"source","idx":"1","redir":0}
        ]}}"#
            .as_slice();
        let legacy = br#"{"fileType":"pdf","pages":["source","note"],"redirectionPageMap":[0,-1]}"#;
        for content in [modern, legacy.as_slice()] {
            for damaged in [false, true] {
                let doc = Document::open_for_reading("n", pdf_members(content, damaged))?;
                assert!(doc.preview_error.is_none());
                assert_eq!(doc.pages.len(), 2);
                assert_eq!(doc.pages[1].id, "note");
                assert!(
                    doc.render(0, 100)
                        .unwrap_err()
                        .to_string()
                        .contains("Page 1")
                );
                for format in [Format::Pdf, Format::PdfZip, Format::Png, Format::Svg] {
                    assert!(doc.export(format, &[0], "Broken", |_, _| Ok(())).is_err());
                }
                let export = doc.export(Format::Pdf, &[1], "Note", |_, _| Ok(()))?;
                assert_eq!(
                    lopdf::Document::load_mem(&export.bytes)?
                        .page_iter()
                        .count(),
                    1
                );
                let original = doc.export(Format::OriginalPdf, &[], "Original", |_, _| Ok(()));
                if damaged {
                    assert_eq!(original?.bytes, b"unreadable original");
                    let archive = doc.export(Format::Rmdoc, &[], "Archive", |_, _| Ok(()))?;
                    let mut zip = zip::ZipArchive::new(Cursor::new(archive.bytes))?;
                    for (path, expected) in pdf_members(content, true) {
                        let mut data = Vec::new();
                        zip.by_name(&path)?.read_to_end(&mut data)?;
                        assert_eq!(data, expected);
                    }
                } else {
                    assert!(original.is_err());
                }
            }
        }
        Ok(())
    }

    #[test]
    fn unknown_or_implicit_original_pages_never_become_blank_notes() -> Result<()> {
        let content = br#"{"fileType":"pdf","pages":["note","source"],"redirectionPageMap":[-1]}"#;
        let mixed = Document::open_for_reading("n", pdf_members(content, false))?;
        assert!(mixed.render(0, 100).is_ok());
        assert!(mixed.render(1, 100).is_err());
        let invalid = br#"{"fileType":"pdf","pages":["note"],"redirectionPageMap":{}}"#;
        assert!(Document::open("n", pdf_members(invalid, true)).is_err());
        let unlisted = br#"{"fileType":"pdf","cPages":{"pages":[]}}"#;
        for damaged in [false, true] {
            let doc = Document::open_for_reading("n", pdf_members(unlisted, damaged))?;
            assert!(doc.pages.is_empty() && doc.preview_error.is_some());
            assert!(Document::open("n", pdf_members(unlisted, damaged)).is_err());
        }
        assert!(Document::local_pdf(b"unreadable original".to_vec()).is_err());
        Ok(())
    }

    #[test]
    fn damaged_pending_member_preserves_only_the_original() -> Result<()> {
        let id = "43854fc1-d698-440d-8405-94b275769332";
        let mut zip = ZipWriter::new(Cursor::new(Vec::new()));
        let opts = SimpleFileOptions::default().compression_method(CompressionMethod::Stored);
        zip.start_file(format!("{id}.content"), opts)?;
        zip.write_all(br#"{"fileType":"notebook","pages":["p"]}"#)?;
        zip.start_file(format!("{id}/p.rm"), opts)?;
        let data = b"sample member";
        zip.write_all(data)?;
        let mut bytes = zip.finish()?.into_inner();
        // Break only the member checksum, leaving the ZIP index and descriptor intact.
        let at = bytes.windows(data.len()).position(|v| v == data).unwrap();
        bytes[at] ^= 1;
        let files = || Files::from([("pending.rmdoc".into(), bytes.clone())]);
        let doc = Document::open_for_reading("pending", files())?;
        assert!(doc.pages.is_empty() && doc.preview_error.is_some() && doc.has_archive());
        assert!(doc.files.is_empty());
        let original = doc.export(Format::Rmdoc, &[], "Original", |_, _| Ok(()))?;
        assert_eq!(original.bytes, bytes);
        assert!(
            Document::open_for_editing_checked("pending", files(), usize::MAX, || Ok(())).is_err()
        );
        let mut polls = 0;
        let interrupted = Document::open_for_reading_checked("pending", files(), || {
            polls += 1;
            ensure!(polls != 3, "interrupted");
            Ok(())
        });
        assert_eq!(interrupted.err().unwrap().to_string(), "interrupted");
        Ok(())
    }

    #[test]
    fn extended_sheet_tiles_skip_only_disjoint_pdf_regions() -> Result<()> {
        let base = Document::open(
            "n",
            Files::from([("n.content".into(), br#"{"pageCount":1}"#.to_vec())]),
        )?;
        let sheet = OutputPage {
            doc: &base,
            index: 0,
            crop: [0.; 4],
            note: Some(Paper::Lined),
        };
        let mut doc = Document::local_pdf(assemble(&[sheet], |_, _| Ok(()))?.bytes)?;
        let page = &mut doc.pages[0];
        page.height *= 2.;
        page.geometry.size.1 *= 2.;
        page.markup.svg = format!(
            r#"<rect y="{}" width="120" height="120" fill="red"/>"#,
            page.height * 0.75
        );
        let size = [page.width as u32, page.height as u32];
        let y = size[1] * 3 / 4;
        let mut raster = doc.renderer();
        let page = &doc.pages[0];
        let (pixels, bounds) = raster.region(page, size, [0, y, 160, 160])?;
        #[cfg(target_vendor = "apple")]
        assert!(raster.pdf.is_none());
        #[cfg(windows)]
        assert!(doc.native_pdf.get().is_none());
        let (tile, _) = raster.foreground(page, pixels, bounds)?;
        assert_eq!(tile.get_pixel(10, 10).0, [255, 0, 0, 255]);
        let full = doc.render(0, size[0])?;
        assert_eq!(
            tile,
            image::imageops::crop_imm(&full, 0, y, 160, 160).to_image()
        );
        let (edge, _) = raster.region(page, size, [0, size[1] / 2 - 64, 160, 128])?;
        assert!(edge.data().iter().any(|&v| v != 255));
        Ok(())
    }
}
