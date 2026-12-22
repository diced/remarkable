//! A single scene traversal defines both sheet bounds and visible artwork. The
//! measurement pass skips geometry generation, template drawing and image decoding.
use super::{
    Document, PT, Page, capture,
    ink::{self, Layer, Stroke},
    paper,
};
use anyhow::{Context, Result, ensure};
use rmapi::files::Orientation;
use rmapi::files::page::{
    Over, Page as NativePage, Tool,
    blocks::{BlockBody, BlocksPage, CrdtId, NodeItem, SceneNode},
};
use std::{collections::HashMap, fmt::Write};

#[cfg(any(target_os = "macos", windows))]
pub(super) mod handwriting;

pub struct Artwork {
    pub svg: String,
    pub(super) images: capture::Images,
    pub warnings: Vec<String>,
}

pub struct Geometry {
    pub base: (f64, f64),
    pub size: (f64, f64),
    pub left: f64,
    pub top: f64,
    pub marked: bool,
    has_ink: bool,
    pub pdf_visible: bool,
    template_visible: bool,
    legacy_landscape: bool,
}
impl Geometry {
    pub fn points(&self, source: bool) -> (f64, f64) {
        let (w, h) = self.size;
        if source {
            (w * PT, h * PT)
        } else {
            ((w * PT).round().max(1.), (h * PT).round().max(1.))
        }
    }
}

pub fn measure(
    data: Option<&[u8]>,
    base: (f64, f64),
    source: bool,
    landscape: bool,
) -> Result<Geometry> {
    let mut pass = Pass::new(base, source, landscape, None);
    if let Some(bytes) = data {
        pass.run(bytes)?;
    }
    pass.finish()
}

pub fn artwork(doc: &Document, page: &Page, standalone: bool) -> Result<Artwork> {
    let geo = &page.geometry;
    let mut pass = Pass::new(
        geo.base,
        page.source.is_some(),
        geo.legacy_landscape,
        Some((doc, page)),
    );
    if standalone {
        pass.images.embed();
    }
    let content = if let Some(path) = &page.scene {
        pass.run(&doc.files[path])?
    } else {
        String::new()
    };
    let mut body = String::new();
    if !pass.images.definitions().is_empty() {
        write!(body, "<defs>{}</defs>", pass.images.definitions())?;
    }
    if page.visible_source().is_none() {
        body.push_str(r#"<rect width="100%" height="100%" fill="white"/>"#);
        if geo.template_visible && page.source.is_none() {
            match paper::template(doc, page) {
                Ok(s) => body.push_str(&s),
                Err(_) => pass.warn("A page template is unavailable."),
            }
        }
    }
    if !page.markup.svg.is_empty() {
        write!(
            body,
            r#"<g transform="translate({} {}) scale({})">{}</g>"#,
            geo.left,
            geo.top,
            1. / PT,
            page.markup.svg
        )?;
    }
    Ok(pass.sheet(page, &body, &content))
}

struct Pass<'a> {
    target: Option<(&'a Document, &'a Page)>,
    geo: Geometry,
    source: bool,
    center: f64,
    right: f64,
    bottom: f64,
    deepest: f64,
    anchors: HashMap<CrdtId, (f64, f64)>,
    images: capture::Images,
    warnings: Vec<String>,
    serial: usize,
    erasers: usize,
    captures: usize,
    points: usize,
    texture_budget: usize,
    ink_only: bool,
    #[cfg(windows)]
    strokes: Option<Vec<Vec<[f32; 2]>>>,
}

impl<'a> Pass<'a> {
    fn new(
        base: (f64, f64),
        source: bool,
        legacy_landscape: bool,
        target: Option<(&'a Document, &'a Page)>,
    ) -> Self {
        Self {
            target,
            source,
            geo: Geometry {
                base,
                size: base,
                left: 0.,
                top: 0.,
                marked: false,
                has_ink: false,
                pdf_visible: true,
                template_visible: true,
                legacy_landscape,
            },
            center: 0.,
            right: base.0,
            bottom: base.1,
            deepest: 0.,
            anchors: HashMap::new(),
            images: Default::default(),
            warnings: Vec::new(),
            serial: 0,
            erasers: 0,
            captures: 0,
            points: 0,
            texture_budget: 64 << 20,
            ink_only: false,
            #[cfg(windows)]
            strokes: None,
        }
    }
    fn origin(&self, page: &Page) -> (f64, f64) {
        let geo = &page.geometry;
        (
            self.center + geo.left + (page.width / PT - geo.size.0) / 2.,
            geo.top,
        )
    }

    fn sheet(self, page: &Page, body: &str, content: &str) -> Artwork {
        let (w, h) = (page.width / PT, page.height / PT);
        let (x, y) = self.origin(page);
        let svg = format!(
            r#"<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" width="{}" height="{}" viewBox="0 0 {w} {h}">{body}<g transform="translate({x} {y})">{content}</g></svg>"#,
            page.width, page.height
        );
        Artwork {
            svg,
            images: self.images,
            warnings: self.warnings,
        }
    }

    fn warn(&mut self, message: &str) {
        if !self.warnings.iter().any(|s| s == message) {
            self.warnings.push(message.into());
        }
    }
    fn bound(&mut self, x: f64, y: f64, r: f64) -> Result<()> {
        ensure!(
            x.abs() <= 131072. && y.abs() <= 131072. && r.is_finite(),
            "Invalid notebook coordinates"
        );
        self.geo.marked = true;
        let x = x + self.center;
        let r = if self.source { 0. } else { r };
        if x < 0. {
            self.geo.left = self.geo.left.max(-x + r)
        }
        if y < 0. {
            self.geo.top = self.geo.top.max(-y + r)
        }
        if x > self.geo.base.0 {
            self.right = self.right.max(x + r)
        }
        self.deepest = self.deepest.max(y);
        self.bottom = self.bottom.max(y + r);
        Ok(())
    }
    fn finish(mut self) -> Result<Geometry> {
        let g = &mut self.geo;
        let (w, h) = g.base;
        ensure!(
            (1.0..=32768.).contains(&w) && (1.0..=131072.).contains(&h),
            "Invalid sheet size"
        );
        if self.source {
            let margin = 5. * 72. / 25.4 / PT;
            if g.left > 0. {
                g.left += margin
            }
            if g.top > 0. {
                g.top += margin
            }
            if self.right > w {
                self.right += margin
            }
            if self.bottom > h {
                self.bottom += margin
            }
        } else {
            if g.left > 0. || self.right > w {
                let extra = ((h - w) / 2.).max(g.left).max(self.right - w);
                g.left = extra;
                self.right = w + extra;
            }
            self.bottom = if self.deepest > h + 47. {
                self.bottom + 47.
            } else {
                h
            };
        }
        g.size = (self.right + g.left, self.bottom + g.top);
        Ok(self.geo)
    }

    fn legacy(&mut self, native: &NativePage) -> Result<String> {
        let page = native.legacy().context("Unsupported native page format")?;
        // Versions 3 and 5 recorded the upright screen, including when the
        // tablet was turned. The original PDF was scaled to fit that screen.
        let orientation = if self.geo.legacy_landscape {
            Orientation::Landscape
        } else {
            Orientation::Portrait
        };
        let (width, height) = self.geo.base;
        let (over, units) = if self.source {
            (
                Over::PdfPage {
                    width: (width * PT) as f32,
                    height: (height * PT) as f32,
                },
                1. / PT,
            )
        } else {
            (Over::Notebook, 1.)
        };
        let frame = native
            .frame(&orientation, over)
            .context("Invalid legacy page size")?;
        let coordinate = |v: f32, limit: f64| {
            let v = f64::from(v) * units;
            // An f32 rounding error at a page edge must not expand the sheet.
            if (v - limit).abs() < 0.01 { limit } else { v }
        };
        let mut svg = Layer::default();
        for layer in &page.layers {
            let mut part = Layer::default();
            for line in &layer.strokes {
                self.serial += 1;
                let points = line
                    .points
                    .iter()
                    .map(|p| {
                        let mut sample = ink::Sample::from(p);
                        let (x, y) = frame.point(p.x, p.y);
                        sample.at.x = coordinate(x, width);
                        sample.at.y = coordinate(y, height);
                        sample.width = (f64::from(frame.width(p.width)) * units).clamp(0.7, 200.);
                        sample
                    })
                    .collect();
                self.stroke(
                    &mut part,
                    Stroke {
                        points,
                        pen: line.pen,
                        color: line.color,
                        rgba: None,
                        thickness: f64::from(frame.width(line.width)) * units,
                    },
                    (0., 0.),
                )?;
            }
            part.place(&mut svg, self.viewport((0., 0.)), (0., 0.))?;
        }
        Ok(svg.svg())
    }

    fn run(&mut self, bytes: &[u8]) -> Result<String> {
        ensure!(bytes.len() <= 8 << 20, "Native page exceeds 8 MiB");
        if !bytes.starts_with(b"reMarkable .lines file, version=6") {
            return self.legacy(&NativePage::read(bytes)?);
        }
        let (blocks, uncertain) = capture::decode_scene(bytes)?;
        if uncertain {
            self.warn("The page background is hidden because its visibility could not be read.");
        }
        let scene = blocks.resolve()?;
        self.geo.template_visible = scene.background_visible.unwrap_or(true);
        self.geo.pdf_visible = scene.root_document_visible.unwrap_or(true);
        if !self.source
            && let Some(size) = paper_size(&blocks)
        {
            self.geo.base = size;
            (self.right, self.bottom) = size;
        }
        self.center = self.geo.base.0 / 2.;
        let full_artwork = self.target.is_some() && !self.ink_only;
        if full_artwork {
            self.images.collect(&blocks);
        }
        // Even ink-only passes need typed text layout for anchored strokes.
        let text = paper::text(scene.text.as_ref(), &blocks, full_artwork)?;
        if let Some(bottom) = text.bottom {
            self.bound(0., bottom, 0.)?
        }
        for b in &blocks.blocks {
            match &b.body {
                BlockBody::TreeNode(n) => {
                    if let Some(a) = &n.anchor {
                        let y = text.anchors.get(&a.id.value).map_or(0., |p| p.1);
                        self.anchors.insert(n.node_id, (a.origin_x.value as f64, y));
                    }
                }
                BlockBody::Unparsed(v) if !matches!(v.block_type, 0 | 9 | 10 | 14) => {
                    self.warn("Some native page objects could not be rendered.")
                }
                _ => (),
            }
        }
        let mut svg = Layer::default();
        svg.plain().push_str(&text.svg);
        self.node(&scene.root, (0., 0.), &mut svg)?;
        Ok(svg.svg())
    }

    fn viewport(&self, (dx, dy): (f64, f64)) -> [f64; 4] {
        let geo = self.target.map_or(&self.geo, |(_, page)| &page.geometry);
        [
            -self.center - geo.left - dx - 2.,
            -geo.top - dy - 2.,
            geo.size.0 + 4.,
            geo.size.1 + 4.,
        ]
    }

    fn stroke(&mut self, out: &mut Layer, stroke: Stroke, (dx, dy): (f64, f64)) -> Result<()> {
        self.points += stroke.points.len();
        ensure!(self.points <= 300_000, "Too many points in a single page");
        let tool = stroke.pen.tool();
        let erasing = tool.is_some_and(Tool::is_eraser);
        let marker = matches!(tool, Some(Tool::Highlighter | Tool::Shader));
        let white = ink::rgb(stroke.color, stroke.rgba, false) == 0xffffff;
        self.geo.has_ink |= !erasing && !marker && !white && !stroke.points.is_empty();
        if self.ink_only && marker {
            return Ok(());
        }
        #[cfg(windows)]
        if self.ink_only
            && let Some((_, page)) = self.target
        {
            // A pen recognizer would recover content hidden by later strokes.
            let (x, y) = self.origin(page);
            if erasing || white {
                self.strokes = None;
            } else if let Some(strokes) = &mut self.strokes
                && !stroke.points.is_empty()
            {
                strokes.push(
                    stroke
                        .points
                        .iter()
                        .map(|p| [(x + dx + p.at.x) as f32, (y + dy + p.at.y) as f32])
                        .collect(),
                );
            }
            return Ok(());
        }
        if erasing {
            if out.len() == 0 {
                return Ok(());
            }
            self.erasers += 1;
            ensure!(self.erasers <= 128, "Too many eraser regions");
        }
        for p in &stroke.points {
            if erasing {
                ensure!(
                    p.at.x.abs() <= 131072. && p.at.y.abs() <= 131072.,
                    "Invalid eraser coordinates"
                );
            } else {
                self.bound(dx + p.at.x, dy + p.at.y, p.width / 2.)?;
            }
        }
        if self.target.is_some() {
            let stroke = if self.ink_only {
                // Normalize pen colors to black, preserving white correction ink.
                Stroke {
                    rgba: Some(if white { 0xffffffff } else { 0xff000000 }),
                    ..stroke
                }
            } else {
                stroke
            };
            stroke.draw(out, self.serial, &mut self.texture_budget)?;
            ensure!(
                out.len() + self.images.size() <= 40 << 20,
                "Oversized page artwork"
            );
        }
        Ok(())
    }

    fn node(&mut self, node: &SceneNode<'_>, parent: (f64, f64), dest: &mut Layer) -> Result<()> {
        if node.visible == Some(false) {
            return Ok(());
        }
        let mut out = Layer::default();
        let (x, y) = self.anchors.get(&node.id).copied().unwrap_or_default();
        let origin = (parent.0 + x, parent.1 + y);
        for item in &node.items {
            self.serial += 1;
            ensure!(self.serial <= 50_000, "Too many notebook items");
            match item {
                NodeItem::Node(child) => self.node(child, origin, &mut out)?,
                NodeItem::Stroke { stroke: s, .. } => {
                    let stroke = Stroke {
                        pen: s.pen,
                        color: s.color,
                        rgba: s.color_rgba,
                        thickness: s.thickness_scale,
                        points: ink::samples(s.pen, &s.points),
                    };
                    self.stroke(&mut out, stroke, origin)?;
                }
                NodeItem::Highlight { highlight: h, .. } => {
                    let rgb = ink::rgb(h.color, h.color_rgba, false);
                    for r in &h.rectangles {
                        if r.width <= 0. || r.height <= 0. {
                            continue;
                        }
                        self.bound(r.x + origin.0, r.y + origin.1, 0.)?;
                        self.bound(r.x + origin.0 + r.width, r.y + origin.1 + r.height, 0.)?;
                        if self.target.is_some() && !self.ink_only {
                            write!(
                                out.plain(),
                                r##"<rect x="{}" y="{}" width="{}" height="{}" fill="#{rgb:06x}" fill-opacity="0.4"/>"##,
                                r.x,
                                r.y,
                                r.width,
                                r.height
                            )?;
                        }
                    }
                }
                NodeItem::Text { value, .. } if value.item_type == 7 => {
                    self.captures += 1;
                    ensure!(self.captures <= 128, "Too many captured images");
                    let Some(quad) = capture::Quad::parse(&value.data) else {
                        self.warn("Invalid image placement.");
                        continue;
                    };
                    for [x, y, _, _] in quad.vertices {
                        self.bound(x + origin.0, y + origin.1, 0.)?
                    }
                    if self.ink_only {
                        // Occlude earlier ink without loading the capture.
                        write!(
                            out.plain(),
                            r#"<polygon points="{}" fill="white"/>"#,
                            quad.points()
                        )?;
                    } else if let Some((doc, p)) = self.target {
                        match quad.svg(&mut self.images, doc, p, self.serial) {
                            Ok(image) => out.plain().push_str(&image),
                            Err(_) => self.warn("A captured image is unavailable."),
                        }
                    }
                }
                _ => self.warn("Unsupported native scene object."),
            }
            ensure!(
                out.len() + self.images.size() <= 40 << 20,
                "Oversized page artwork"
            );
        }
        out.place(dest, self.viewport(origin), (x, y))
    }
}

fn paper_size(blocks: &BlocksPage) -> Option<(f64, f64)> {
    blocks
        .blocks
        .iter()
        .filter_map(|b| match &b.body {
            BlockBody::SceneInfo(s) => s.size(),
            _ => None,
        })
        .filter(|size| {
            (100.0..=32768.).contains(&size.value.0) && (100.0..=131072.).contains(&size.value.1)
        })
        .max_by_key(|v| (v.timestamp.counter, v.timestamp.author))
        .map(|v| v.value)
}
