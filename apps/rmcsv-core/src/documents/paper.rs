use super::{Document, Page, fonts};
use anyhow::{Context, Result, ensure};
mod typed;
use rmapi::files::{
    Template,
    template::{Mark, PageSize, PageTemplate, PathStep, Rgba},
};
use std::{
    collections::HashMap,
    fmt::Write,
    sync::{Arc, Mutex},
};
pub(super) use typed::layout as text;

fn escape(text: &str) -> String {
    text.chars()
        .filter(|&c| !c.is_control() || c == '\t' || c == '\n')
        .collect::<String>()
        .replace('&', "&amp;")
        .replace('<', "&lt;")
        .replace('>', "&gt;")
}

fn color(paint: Option<Rgba>) -> String {
    paint
        .map(|c| format!("#{:06x}", c.to_argb() & 0xffffff))
        .unwrap_or_else(|| "none".into())
}

#[derive(Default)]
pub(super) struct Templates {
    // A duplicate basename cannot unambiguously identify a template.
    paths: HashMap<String, Option<String>>,
    last: Mutex<Option<Background>>,
}

struct Background {
    name: String,
    size: [f64; 3],
    svg: Arc<str>,
}

impl Templates {
    pub fn index(files: &super::Files) -> Self {
        let mut templates = Self::default();
        for path in files.keys() {
            if let Some(stem) = path.strip_suffix(".template") {
                let name = stem.rsplit('/').next().unwrap_or(stem);
                templates
                    .paths
                    .entry(name.to_owned())
                    .and_modify(|entry| *entry = None)
                    .or_insert_with(|| Some(path.clone()));
            }
        }
        templates
    }

    fn load(&self, doc: &Document, name: &str) -> Result<Template> {
        let stem = name
            .strip_suffix(":p")
            .or_else(|| name.strip_suffix(":l"))
            .unwrap_or(name);
        if let Some(path) = self.paths.get(stem) {
            let path = path.as_ref().context("Ambiguous page template")?;
            return Ok(Template::parse(&doc.files[path], 0)?);
        }
        match PageTemplate::parse(name) {
            Some(PageTemplate::BuiltIn(paper)) => Ok(paper.template()),
            _ => anyhow::bail!("Template missing"),
        }
    }
}

pub(super) fn template(doc: &Document, page: &Page) -> Result<Arc<str>> {
    let name = page.template.trim();
    if name.is_empty() || name.eq_ignore_ascii_case("blank") {
        return Ok(Arc::default());
    }
    let (w, h) = page.geometry.size;
    let size = [w, page.geometry.base.1, h];
    let templates = &doc.templates;
    if let Some(last) = &*templates.last.lock().unwrap()
        && last.name == name
        && last.size == size
    {
        return Ok(last.svg.clone());
    }
    let model = templates.load(doc, name)?;
    let surface = PageSize::new(w as f32, size[1] as f32)?.scrolled(h as f32)?;
    let svg: Arc<str> = draw(model, surface)?.into();
    // Consecutive pages often use the same grid. Retain only one small pattern.
    if svg.len() <= 512 * 1024 {
        *templates.last.lock().unwrap() = Some(Background {
            name: name.to_owned(),
            size,
            svg: svg.clone(),
        });
    }
    Ok(svg)
}

fn draw(model: Template, size: PageSize) -> Result<String> {
    let drawing = model.layout(size)?;
    let mut svg = String::new();
    for mark in drawing.marks() {
        match mark {
            Mark::Shape(shape) => {
                let fill = color(shape.fill);
                let stroke = color(shape.stroke);
                let width = shape.stroke_width.max(0.5);
                write!(
                    svg,
                    r#"<path stroke="{stroke}" fill="{fill}" stroke-width="{width}" stroke-linecap="square" stroke-linejoin="bevel""#
                )?;
                if let Some(c) = shape.stroke.filter(|c| c.alpha != 255) {
                    write!(svg, r#" stroke-opacity="{}""#, c.alpha as f64 / 255.)?
                }
                if let Some(c) = shape.fill.filter(|c| c.alpha != 255) {
                    write!(svg, r#" fill-opacity="{}""#, c.alpha as f64 / 255.)?
                }
                if !shape.dash.is_empty() {
                    svg.push_str(" stroke-dasharray=\"");
                    for dash in shape.dash {
                        write!(svg, "{dash} ")?
                    }
                    svg.push('"');
                }
                svg.push_str(" d=\"");
                for step in shape.steps {
                    match step {
                        PathStep::MoveTo { x, y } => write!(svg, "M{x} {y}")?,
                        PathStep::LineTo { x, y } => write!(svg, "L{x} {y}")?,
                        PathStep::CubicTo {
                            x1,
                            y1,
                            x2,
                            y2,
                            x,
                            y,
                        } => write!(svg, "C{x1} {y1} {x2} {y2} {x} {y}")?,
                        PathStep::Close => svg.push('Z'),
                    }
                }
                svg.push_str("\"/>")
            }
            Mark::Text(t) => {
                write!(
                    svg,
                    r#"<text x="{}" y="{}" font-size="{}" font-family="sans-serif" font-weight="{}" fill="{}">{}</text>"#,
                    t.x,
                    t.y,
                    t.font_size,
                    if t.bold { 700 } else { 400 },
                    color(Some(t.color)),
                    escape(t.text)
                )?;
            }
            _ => (),
        }
        ensure!(svg.len() <= 8 << 20, "Oversized page template");
    }
    Ok(svg)
}
