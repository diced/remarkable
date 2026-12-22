//! xochitl stores capture filenames and UV-mapped quads separately in v6 scenes.
use super::{Document, Page};
use anyhow::{Context, Result, ensure};
use base64::{Engine, engine::general_purpose::STANDARD};
use resvg::usvg::ImageKind;
use rmapi::files::page::blocks::{BlockBody, BlocksPage, CrdtId, LwwValue, SceneInfo, SceneItem};
use std::{
    borrow::Cow,
    collections::{HashMap, HashSet},
    fmt::Write,
    io::Cursor,
    sync::Arc,
};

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
        self.field()
    }
    fn field(&mut self) -> Option<Self> {
        let len = u32::from_le_bytes(self.take(4)?.try_into().ok()?);
        Some(Self(self.take(len as usize)?))
    }
    fn coord(&mut self) -> Option<f64> {
        let n = f32::from_le_bytes(self.take(4)?.try_into().ok()?) as f64;
        (n.is_finite() && n.abs() <= 131072.).then_some(n)
    }
}

// A scene-info update may carry only one register, without the current
// layer required by rmapi. Read all writes, including fields in its opaque
// tail, with the same counter/author ordering as complete records.
#[derive(Default)]
struct Visibility {
    template: Option<LwwValue<bool>>,
    original: Option<LwwValue<bool>>,
}

impl Visibility {
    fn read(&mut self, bytes: &[u8]) -> Option<()> {
        let mut body = Reader(bytes);
        if bytes.is_empty() {
            return None;
        }
        while !body.0.is_empty() {
            let tag = body.variable()?;
            if tag & 15 != 12 {
                return None;
            }
            let mut field = body.field()?;
            let slot = match tag {
                0x2c => &mut self.template,
                0x3c => &mut self.original,
                _ => continue,
            };
            let timestamp = if field.0.first() == Some(&0x1f) {
                field.byte()?;
                CrdtId::new(field.byte()?, field.variable()? as u64)
            } else {
                CrdtId::END
            };
            let value = match field.0 {
                [0x21, 0] => false,
                [0x21, 1] => true,
                _ => return None,
            };
            match slot {
                Some(old) if old.timestamp > timestamp => (),
                Some(old) if old.timestamp == timestamp && old.value != value => return None,
                _ => *slot = Some(LwwValue { timestamp, value }),
            }
        }
        Some(())
    }
}

fn scene_item(block: &BlockBody) -> Option<(CrdtId, bool)> {
    fn state<T>(entry: &SceneItem<T>) -> (CrdtId, bool) {
        let item = &entry.item;
        (
            item.item_id,
            item.deleted_length > 0 || item.value.is_none(),
        )
    }
    Some(match block {
        BlockBody::Group(v) => state(v),
        BlockBody::Stroke(v) => state(v),
        BlockBody::Highlight(v) => state(v),
        BlockBody::Text(v) => state(v),
        BlockBody::Tombstone(v) => (v.item.item_id, true),
        _ => return None,
    })
}

pub(super) fn decode(data: &[u8]) -> Result<BlocksPage> {
    Ok(decode_scene(data)?.0)
}

// rmapi knows the common scene item envelope and CRDT ordering. Mark capture
// blocks as opaque scene items in memory so it resolves deleted and hidden ones.
pub(super) fn decode_scene(data: &[u8]) -> Result<(BlocksPage, bool)> {
    let mut bytes = Cow::Borrowed(data);
    let mut visibility = Visibility::default();
    let mut uncertain = false;
    let mut at = 43usize;
    while at < data.len() {
        let header = data.get(at..at + 8).context("Incomplete notebook block")?;
        let length = u32::from_le_bytes(header[..4].try_into()?);
        let next = (at + 8)
            .checked_add(length as usize)
            .context("Oversized notebook block")?;
        let raw = data.get(at + 8..next).context("Truncated notebook scene")?;
        match header[7] {
            13 => uncertain |= visibility.read(raw).is_none(),
            15 => bytes.to_mut()[at + 7] = 6,
            _ => (),
        }
        at = next;
    }
    if uncertain {
        // A later readable write cannot establish which damaged record won.
        let hidden = Some(LwwValue {
            timestamp: CrdtId::END,
            value: false,
        });
        visibility.original = hidden;
        visibility.template = hidden;
    }
    let mut page = BlocksPage::read(&bytes)?;
    let mut removed = HashSet::new();
    let mut nodes = HashMap::new();
    for block in &mut page.blocks {
        if matches!(&block.body, BlockBody::Unparsed(v) if v.block_type == 13) {
            block.body = BlockBody::SceneInfo(SceneInfo::new(LwwValue {
                timestamp: CrdtId::END,
                value: CrdtId::END,
            }));
        }
        match &mut block.body {
            BlockBody::SceneInfo(info) => {
                info.root_document_visible = visibility.original;
                info.background_visible = visibility.template;
            }
            BlockBody::TreeNode(node) => {
                let key = (node.node_id, node.visible.timestamp);
                ensure!(
                    nodes
                        .insert(key, node.visible.value)
                        .is_none_or(|v| v == node.visible.value),
                    "Conflicting notebook layer visibility"
                );
            }
            BlockBody::Unparsed(v) if matches!(v.block_type, 2 | 8) => {
                anyhow::bail!("Unreadable notebook visibility or deletion record");
            }
            item => {
                if let Some((id, true)) = scene_item(item) {
                    removed.insert(id);
                }
            }
        }
    }
    // A merge can retain a live record beside its tombstone. Keep the
    // tombstone so neighbouring items can still resolve their positions.
    if !removed.is_empty() {
        page.blocks.retain(
            |block| !matches!(scene_item(&block.body), Some((id, false)) if removed.contains(&id)),
        );
    }
    Ok((page, uncertain))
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

#[cfg(test)]
mod tests {
    use super::*;
    use crate::documents::{Files, Format};
    use lopdf::{Document as Pdf, Object, Stream, dictionary};

    fn scene(blocks: &[(u8, &[u8])]) -> Vec<u8> {
        let mut bytes = b"reMarkable .lines file, version=6".to_vec();
        bytes.resize(43, b' ');
        for &(kind, data) in blocks {
            bytes.extend((data.len() as u32).to_le_bytes());
            bytes.extend([0, 1, 1, kind]);
            bytes.extend(data);
        }
        bytes
    }

    fn background() -> Result<Vec<u8>> {
        let mut pdf = Pdf::with_version("1.7");
        let root = pdf.new_object_id();
        let font =
            pdf.add_object(dictionary! {"Type"=>"Font","Subtype"=>"Type1","BaseFont"=>"Helvetica"});
        let content = pdf.add_object(Stream::new(
            dictionary! {},
            b"0 0 100 100 re f BT /F1 10 Tf 10 20 Td (Source) Tj ET".to_vec(),
        ));
        let page = pdf.add_object(dictionary! {
            "Type"=>"Page","Parent"=>root,"MediaBox"=>vec![0.into(),0.into(),100.into(),100.into()],
            "Resources"=>dictionary!{"Font"=>dictionary!{"F1"=>font}},"Contents"=>content
        });
        pdf.objects.insert(
            root,
            dictionary! {"Type"=>"Pages","Kids"=>vec![Object::Reference(page)],"Count"=>1}.into(),
        );
        let catalog = pdf.add_object(dictionary! {"Type"=>"Catalog","Pages"=>root});
        pdf.trailer.set("Root", catalog);
        let mut bytes = Vec::new();
        pdf.save_to(&mut bytes)?;
        Ok(bytes)
    }

    #[test]
    fn visibility_controls_preview_search_and_export_together() -> Result<()> {
        let pdf = background()?;
        let field = |author, counter, value| [0x3c, 5, 0, 0, 0, 0x1f, author, counter, 0x21, value];
        let hide = field(2, 5, 0);
        let show = field(1, 6, 1);
        let current = [0x1c, 6, 0, 0, 0, 0x1f, 1, 1, 0x2f, 0, 1];
        let complete = [current.as_slice(), &hide].concat();
        let mut template = hide;
        template[0] = 0x2c;
        for (records, visible, warning) in [
            (vec![complete.as_slice()], false, false),
            (vec![&[0x3c, 2, 0, 0, 0, 0x21, 0]], false, false),
            (vec![&hide, &field(1, 5, 1)], false, false),
            (vec![&show, &hide], true, false),
            (vec![&template], true, false),
            (vec![&hide, &field(2, 5, 1)], false, true),
            (vec![&field(2, 5, 2), &show], false, true),
            (vec![&[0x3c, 4, 0, 0, 0, 0x1f, 2, 3, 0x21]], false, true),
        ] {
            let blocks: Vec<_> = records.into_iter().map(|v| (13, v)).collect();
            let files = Files::from([
                ("n.pdf".into(), pdf.clone()),
                ("n/0.rm".into(), scene(&blocks)),
            ]);
            let doc = Document::open("n", files)?;
            let mut found = false;
            doc.visit_page_text(
                || Ok(()),
                |_, text| {
                    found |= text.contains("Source");
                    Ok(())
                },
            )?;
            assert_eq!(found, visible);
            let out = doc.export(Format::Pdf, &[0], "Test", |_, _| Ok(()))?;
            assert_eq!(
                out.warnings.iter().any(|w| w.contains("visibility")),
                warning
            );
            assert_eq!(out.bytes.windows(9).any(|s| s == b"/Original"), visible);
            for book in [&doc, &Document::local_pdf(out.bytes)?] {
                assert_eq!(
                    book.render(0, 100)?.get_pixel(50, 50).0[0],
                    if visible { 0 } else { 255 }
                );
            }
        }
        Ok(())
    }

    #[test]
    fn a_tombstone_keeps_its_place_and_never_revives_a_stale_item() -> Result<()> {
        let item = |id, left| {
            [
                0x1f, 0, 1, 0x2f, 1, id, 0x3f, left, left, 0x4f, 0, 0, 0x54, 0, 0, 0, 0,
            ]
        };
        let mark = |id, left| [item(id, left).as_slice(), &[0x6c, 1, 0, 0, 0, 1]].concat();
        let first = mark(1, 0);
        let next = mark(2, 1);
        let deleted = item(1, 0);
        let page = decode(&scene(&[(6, &first), (6, &next), (8, &deleted)]))?;
        let resolved = page.resolve()?;
        assert!(
            matches!(resolved.root.items.as_slice(), [rmapi::files::page::blocks::NodeItem::Text { id, .. }] if *id == CrdtId::new(1,2))
        );
        for kind in [2, 8] {
            assert!(decode(&scene(&[(6, &first), (kind, &[0xff])])).is_err());
        }
        Ok(())
    }
}
