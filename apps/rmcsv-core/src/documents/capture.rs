//! xochitl stores capture filenames and UV-mapped quads separately in v6 scenes.
use super::{Document, Page};
use anyhow::{Context, Result, ensure};
use base64::{Engine, engine::general_purpose::STANDARD};
use resvg::usvg::ImageKind;
use rmapi::files::page::blocks::{BlockBody, BlocksPage};
use std::{borrow::Cow, collections::HashMap, fmt::Write, io::Cursor, sync::Arc};

type ImageConstructor = fn(Arc<Vec<u8>>) -> ImageKind;
type Names = HashMap<[u8; 16], String>;

#[derive(Default)]
pub(super) struct Images {
    names: Names,
    defined: HashMap<String, usize>,
    definitions: String,
    encoded_size: usize,
    local: Vec<ImageKind>,
    embed: bool,
}
struct Reader<'a>(&'a [u8]);
impl<'a> Reader<'a> {
    fn take(&mut self, n: usize) -> Option<&'a [u8]> {
        let (head, rest) = self.0.split_at_checked(n)?;
        self.0 = rest;
        Some(head)
    }
    fn byte(&mut self) -> Option<u8> {
        self.take(1)?.first().copied()
    }
    fn variable(&mut self) -> Option<usize> {
        let mut n = 0;
        for shift in (0..56).step_by(7) {
            let b = self.byte()?;
            n |= usize::from(b & 127) << shift;
            if b & 128 == 0 {
                return Some(n);
            }
        }
        None
    }
    fn optional_id(&mut self, tag: u8) -> Option<()> {
        if self.0.first() == Some(&tag) {
            self.take(2)?;
            self.variable()?;
        }
        Some(())
    }
    fn sub(&mut self, tag: u8) -> Option<Self> {
        if self.byte()? != tag {
            return None;
        }
        let len = u32::from_le_bytes(self.take(4)?.try_into().ok()?);
        Some(Self(self.take(len as usize)?))
    }
    fn coord(&mut self) -> Option<f64> {
        let n = f32::from_le_bytes(self.take(4)?.try_into().ok()?) as f64;
        (n.is_finite() && n.abs() <= 131072.).then_some(n)
    }
}

// rmapi knows the common scene item envelope and CRDT ordering. Mark capture
// blocks as opaque scene items in memory so it resolves deleted and hidden ones.
pub(super) fn decode(data: &[u8]) -> Result<BlocksPage> {
    let mut bytes = Cow::Borrowed(data);
    let mut at = 43;
    while at < data.len() {
        let header = data.get(at..at + 8).context("Incomplete notebook block")?;
        let length = u32::from_le_bytes(header[..4].try_into()?);
        if header[7] == 15 {
            bytes.to_mut()[at + 7] = 6;
        }
        at += 8 + length as usize;
    }
    ensure!(at == data.len(), "Truncated notebook scene");
    Ok(BlocksPage::read(&bytes)?)
}

fn names(blocks: &BlocksPage) -> Names {
    fn parse(data: &[u8], out: &mut Names) -> Option<()> {
        let mut list = Reader(data).sub(0x1c)?;
        for _ in 0..list.variable()?.min(2048) {
            let mut row = list.sub(0x0c)?;
            let key = row.take(16)?.try_into().ok()?;
            let mut name = row.sub(0x1c)?;
            name.optional_id(0x1f)?;
            let mut text = name.sub(0x2c)?;
            let len = text.variable()?;
            text.byte()?;
            if len > 255 {
                continue;
            }
            let path = std::str::from_utf8(text.take(len)?).ok()?;
            if !path.starts_with('.')
                && !path.contains(['/', '\\', ':'])
                && !path.chars().any(char::is_control)
            {
                out.insert(key, path.to_owned());
            }
        }
        Some(())
    }
    let mut out = Names::new();
    for block in &blocks.blocks {
        if let BlockBody::Unparsed(raw) = &block.body
            && raw.block_type == 14
        {
            parse(&raw.data, &mut out);
        }
    }
    out
}

fn attachment<'a>(doc: &'a Document, page: &Page, name: &str) -> Option<&'a [u8]> {
    let folder = format!("{}/{}/", doc.id, page.id);
    if let Some(data) = doc.files.get(&format!("{folder}{name}")) {
        return Some(data);
    }
    let suffix = format!("/{name}");
    let mut local = doc
        .files
        .range(folder.clone()..)
        .take_while(|(key, _)| key.starts_with(&folder))
        .filter(|(key, _)| key.ends_with(&suffix));
    if let Some((_, first)) = local.next() {
        return local.next().is_none().then_some(first);
    }
    // Older archives can store a shared attachment outside the page folder.
    let mut all = doc.files.iter().filter(|(key, _)| key.ends_with(&suffix));
    let (_, first) = all.next()?;
    all.next().is_none().then_some(first)
}

impl Images {
    pub fn collect(&mut self, blocks: &BlocksPage) {
        self.names = names(blocks);
    }

    pub fn embed(&mut self) {
        self.embed = true;
    }

    pub fn resolve(&self, path: &str) -> Option<ImageKind> {
        let id = path.strip_prefix("capture:")?.parse::<usize>().ok()?;
        self.local.get(id).cloned()
    }

    pub fn size(&self) -> usize {
        self.definitions.len() + self.encoded_size
    }

    pub fn definitions(&self) -> &str {
        &self.definitions
    }

    fn define(&mut self, key: &[u8; 16], doc: &Document, page: &Page) -> Result<usize> {
        let name = self.names.get(key).context("Unknown capture")?;
        if let Some(&id) = self.defined.get(name) {
            return Ok(id);
        }
        let bytes = attachment(doc, page, name).context("Missing capture image")?;
        ensure!(bytes.len() <= 8 << 20, "Oversized capture");
        let reader = image::ImageReader::new(Cursor::new(bytes)).with_guessed_format()?;
        let format = reader.format().context("Unsupported capture type")?;
        let (w, h) = reader.into_dimensions()?;
        ensure!(
            u64::from(w) * u64::from(h) <= 16_000_000,
            "Oversized capture dimensions"
        );
        let (mime, kind): (&str, ImageConstructor) = match format {
            image::ImageFormat::Png => ("image/png", ImageKind::PNG),
            image::ImageFormat::Jpeg => ("image/jpeg", ImageKind::JPEG),
            image::ImageFormat::WebP => ("image/webp", ImageKind::WEBP),
            _ => anyhow::bail!("Unsupported capture type"),
        };
        let id = self.defined.len();
        write!(
            self.definitions,
            r#"<image id="capture{id}" width="1" height="1" preserveAspectRatio="none" xlink:href=""#
        )?;
        if self.embed {
            write!(self.definitions, "data:{mime};base64,")?;
            STANDARD.encode_string(bytes, &mut self.definitions);
        } else {
            // Each placement resolves to the same bytes. Preserve the artwork
            // budget as if this were a standalone SVG.
            self.encoded_size += bytes.len().div_ceil(3) * 4;
            self.local.push(kind(Arc::new(bytes.to_vec())));
            write!(self.definitions, "capture:{id}")?;
        }
        self.definitions.push_str(r#""/>"#);
        self.defined.insert(name.clone(), id);
        Ok(id)
    }
}

pub(super) struct Quad {
    key: [u8; 16],
    pub vertices: [[f64; 4]; 4],
}
impl Quad {
    pub fn parse(data: &[u8]) -> Option<Self> {
        let mut c = Reader(data);
        let mut id = c.sub(0x1c)?;
        id.optional_id(0x1f)?;
        if id.0.first() == Some(&0x2c) {
            id = id.sub(0x2c)?;
        }
        let key = id.take(16)?.try_into().ok()?;
        c.optional_id(0x2f)?;
        let mut points = c.sub(0x3c)?;
        if points.variable()? != 16 {
            return None;
        }
        let mut vertices = [[0.; 4]; 4];
        for v in &mut vertices {
            for xy in v {
                *xy = points.coord()?;
            }
        }
        Some(Self { key, vertices })
    }

    pub fn points(&self) -> String {
        self.vertices
            .map(|[x, y, _, _]| format!("{x},{y}"))
            .join(" ")
    }

    pub fn svg(
        &self,
        images: &mut Images,
        doc: &Document,
        page: &Page,
        index: usize,
    ) -> Result<String> {
        let [[x, y, u, v], [x1, y1, u1, v1], _, [x2, y2, u2, v2]] = self.vertices;
        let (du, dv, eu, ev) = (u1 - u, v1 - v, u2 - u, v2 - v);
        let det = du * ev - eu * dv;
        ensure!(det.abs() > 1e-8, "Invalid capture transform");
        let row = |p: f64, q: f64, r: f64| {
            let a = ((q - p) * ev - (r - p) * dv) / det;
            let b = ((r - p) * du - (q - p) * eu) / det;
            (a, b, p - u * a - v * b)
        };
        let (a, c, tx) = row(x, x1, x2);
        let (b, d, ty) = row(y, y1, y2);
        let points = self.points();
        let id = images.define(&self.key, doc, page)?;
        Ok(format!(
            r##"<clipPath id="cut{index}"><polygon points="{points}"/></clipPath><g clip-path="url(#cut{index})"><use xlink:href="#capture{id}" transform="matrix({a} {b} {c} {d} {tx} {ty})"/></g>"##
        ))
    }
}
