//! Widths are in paper units. Packed points store four ticks per unit.
#[cfg(target_vendor = "apple")]
use super::quartz::Path;
#[cfg(windows)]
use super::winpath::Path;
use anyhow::{Result, ensure};
use kurbo::{Point, Rect, Vec2};
use rmapi::files::page::{
    Color, Pen, Tool,
    blocks::{FloatPoint, Points},
};
use std::fmt::Write;

#[derive(Clone, Copy)]
pub struct Sample {
    pub at: Point,
    pub width: f64,
    pressure: f64,
    speed: f64,
}

impl From<&FloatPoint> for Sample {
    fn from(p: &FloatPoint) -> Self {
        Self {
            at: Point::new(p.x.into(), p.y.into()),
            width: p.width.into(),
            pressure: p.pressure.into(),
            speed: p.speed as f64 * 4.,
        }
    }
}

pub fn samples(pen: Pen, points: &Points) -> Vec<Sample> {
    let mut out: Vec<Sample> = match points {
        Points::Float(ps) => ps.iter().map(Sample::from).collect(),
        Points::Packed(ps) => ps
            .iter()
            .map(|p| Sample {
                at: Point::new(p.x.into(), p.y.into()),
                width: p.width as f64 / 4.,
                pressure: p.pressure as f64 / 255.,
                speed: p.speed as f64,
            })
            .collect(),
        _ => Vec::new(),
    };
    for p in &mut out {
        p.width *= match pen {
            Pen::Marker2 => 0.74,
            Pen::Pencil2 | Pen::MechanicalPencil2 => 0.69,
            Pen::Brush2 => 0.72 * brush(p.pressure),
            _ => 1.,
        };
        p.width = p.width.clamp(0.7, 200.);
    }
    out
}

fn brush(pressure: f64) -> f64 {
    let curve = [
        (0.19, 0.),
        (0.22, 0.23),
        (0.28, 0.45),
        (0.34, 0.68),
        (0.41, 0.9),
        (0.47, 1.),
    ];
    for &[(x, y), (u, v)] in curve.array_windows() {
        if pressure < u {
            return y + (v - y) * ((pressure - x) / (u - x)).max(0.);
        }
    }
    1.
}

pub fn rgb(color: Color, rgba: Option<u32>, marker: bool) -> u32 {
    if let Some(bits) = rgba {
        return bits & 0xffffff;
    }
    let code = color.code();
    if marker {
        match code {
            3 | 9 | 13 => return 0xfefd60,
            4 | 10 => return 0xa9fa5c,
            5 => return 0xff55cf,
            8 => return 0,
            _ => (),
        }
    }
    [
        0, 0x909090, 0xffffff, 0xfade29, 0x29b859, 0xf270b3, 0x304ae0, 0xc23132, 0x808080,
        0xfade29, 0x91da71, 0x74d2e8, 0xc07fd2, 0xfae719, 0xbeeafe, 0xffc38c, 0xc7c7c6,
    ]
    .get(code as usize)
    .copied()
    .unwrap_or(0)
}

pub struct Stroke {
    pub pen: Pen,
    pub color: Color,
    pub rgba: Option<u32>,
    pub thickness: f64,
    pub points: Vec<Sample>,
}

struct Run {
    darken: bool,
    svg: String,
    bounds: Option<Rect>,
}

struct Cut {
    end: usize,
    serial: usize,
    shape: Path,
    bounds: Rect,
}

#[derive(Default)]
pub(super) struct Layer {
    runs: Vec<Run>,
    cuts: Vec<Cut>,
    completed_bytes: usize,
}

impl Layer {
    pub fn len(&self) -> usize {
        self.completed_bytes + self.runs.last().map_or(0, |run| run.svg.len())
    }

    pub fn plain(&mut self) -> &mut String {
        self.paint(false, None)
    }

    fn paint(&mut self, darken: bool, bounds: Option<Rect>) -> &mut String {
        if darken
            || self.runs.last().is_none_or(|run| run.darken)
            || self
                .cuts
                .last()
                .is_some_and(|cut| cut.end == self.runs.len())
        {
            self.completed_bytes = self.len();
            self.runs.push(Run {
                darken,
                svg: String::new(),
                bounds,
            });
        } else if let Some(last) = self.runs.last_mut() {
            last.bounds = last.bounds.zip(bounds).map(|(a, b)| a.union(b));
        }
        &mut self.runs.last_mut().unwrap().svg
    }

    // Clip groups are isolated. Blend each highlighter or shader stroke with
    // the page after clipping, never against a transparent temporary layer.
    pub fn svg(self) -> String {
        self.runs
            .into_iter()
            .map(|run| {
                if run.darken {
                    format!(r#"<g style="mix-blend-mode:darken">{}</g>"#, run.svg)
                } else {
                    run.svg
                }
            })
            .collect()
    }

    // Walk backward so an eraser affects only earlier siblings. Reuse a
    // region's clip and skip cuts that cannot touch this run of ink.
    fn clip(&mut self, viewport: [f64; 4], defs: &mut String) -> Result<()> {
        let mut visible = Path::viewport(viewport);
        let mut applied = Vec::new();
        let mut id = String::new();
        for (i, run) in self.runs.iter_mut().enumerate().rev() {
            let active: Vec<_> = (0..self.cuts.len())
                .rev()
                .take_while(|&j| self.cuts[j].end > i)
                .filter(|&j| {
                    run.bounds
                        .is_none_or(|b| !b.intersect(self.cuts[j].bounds).is_zero_area())
                })
                .collect();
            if active.is_empty() {
                continue;
            }
            if active != applied {
                if !active.starts_with(&applied) {
                    visible = Path::viewport(viewport);
                    applied.clear();
                }
                for &j in &active[applied.len()..] {
                    visible = visible.subtract(&self.cuts[j].shape)?;
                }
                let path = visible.svg();
                id.clear();
                if !path.is_empty() {
                    write!(id, "e{}_{}", self.cuts[active[0]].serial, i)?;
                    write!(defs, r#"<clipPath id="{id}"><path d="{path}"/></clipPath>"#)?;
                    ensure!(defs.len() <= 40 << 20, "Oversized page artwork");
                }
                applied = active;
            }
            if id.is_empty() {
                run.svg.clear();
            } else {
                run.svg = format!(r#"<g clip-path="url(#{id})">{}</g>"#, run.svg);
            }
        }
        Ok(())
    }

    pub fn place(mut self, dest: &mut Layer, viewport: [f64; 4], (x, y): (f64, f64)) -> Result<()> {
        if !self.cuts.is_empty() {
            self.clip(viewport, dest.plain())?;
        }
        for run in self.runs {
            if run.svg.is_empty() {
                continue;
            }
            let out = dest.paint(run.darken, run.bounds.map(|rect| rect + Vec2::new(x, y)));
            if x != 0. || y != 0. {
                write!(out, r#"<g transform="translate({x} {y})">{}</g>"#, run.svg)?;
            } else if out.is_empty() {
                *out = run.svg;
            } else {
                out.push_str(&run.svg);
            }
        }
        ensure!(dest.len() <= 40 << 20, "Oversized page artwork");
        Ok(())
    }
}

impl Stroke {
    pub fn draw(&self, layer: &mut Layer, serial: usize, texture_budget: &mut usize) -> Result<()> {
        let Some(start) = self.points.first() else {
            return Ok(());
        };
        let tool = self.pen.tool();
        let (rect, widest) = self.points.iter().fold(
            (Rect::from_points(start.at, start.at), 0f64),
            |(rect, w), p| (rect.union_pt(p.at), w.max(p.width)),
        );
        if tool.is_some_and(Tool::is_eraser) {
            let width = start.width.max(1.).max(self.thickness);
            ensure!(
                self.thickness.is_finite() && width <= 262144.,
                "Invalid eraser width"
            );
            let shape = Path::eraser(
                self.points.iter().map(|p| p.at),
                width,
                tool == Some(Tool::EraseArea),
            )?;
            layer.cuts.push(Cut {
                end: layer.runs.len(),
                serial,
                shape,
                bounds: rect.inflate(width / 2., width / 2.),
            });
            return Ok(());
        }
        let highlighter = tool == Some(Tool::Highlighter);
        let marker = highlighter || tool == Some(Tool::Shader);
        let ink = rgb(self.color, self.rgba, marker);
        let opacity = match self.rgba.unwrap_or(0) >> 24 {
            0 if tool == Some(Tool::Shader) || (marker && self.color.code() == 8) => 0.251,
            0 => 1.,
            alpha => alpha as f64 / 255.,
        };
        let svg = layer.paint(marker, Some(rect.inflate(widest + 2., widest + 2.)));
        let radius = start.width / 2.;
        let Point { x, y } = start.at;
        let dot = self.points.iter().all(|p| p.at == start.at);
        if dot {
            if highlighter {
                write!(
                    svg,
                    r##"<rect x="{}" y="{}" width="{}" height="{}" fill="#{ink:06x}" opacity="{opacity}"/>"##,
                    x - radius,
                    y - radius,
                    start.width,
                    start.width
                )?;
            } else {
                write!(
                    svg,
                    r##"<circle cx="{x}" cy="{y}" r="{radius}" fill="#{ink:06x}" opacity="{opacity}"/>"##
                )?;
            }
            return Ok(());
        }
        let mask = if self.pen == Pen::Ballpoint2 {
            texture(&self.points, texture_budget)
        } else {
            None
        };
        if let Some(path) = &mask {
            if path.is_empty() {
                return Ok(());
            }
            write!(
                svg,
                r#"<clipPath id="b{serial}"><path d="{path}"/></clipPath><g clip-path="url(#b{serial})">"#
            )?;
        }
        if highlighter
            || tool == Some(Tool::Fineliner)
            || self
                .points
                .iter()
                .all(|p| (p.width - start.width).abs() < 0.15)
        {
            let width = self.points.iter().map(|p| p.width).sum::<f64>() / self.points.len() as f64;
            let join = if highlighter {
                r#"stroke-linecap="butt" stroke-linejoin="miter" stroke-miterlimit="2""#
            } else {
                r#"stroke-linecap="round" stroke-linejoin="round""#
            };
            write!(
                svg,
                r##"<polyline points="{}" fill="none" stroke="#{ink:06x}" stroke-width="{width:.2}" {join} opacity="{opacity}"/>"##,
                line(&self.points)
            )?;
        } else {
            write!(
                svg,
                r##"<path d="{}" fill="#{ink:06x}" opacity="{opacity}"/>"##,
                outline(&self.points)
            )?;
        }
        if mask.is_some() {
            svg.push_str("</g>")
        }
        Ok(())
    }
}
// Keep the original samples for ink texture. Collapse straight runs in the
// outline only when both the path and the width stay within a subpixel.
fn segments(points: &[Sample]) -> impl Iterator<Item = (Sample, Sample)> + '_ {
    let mut start = 0;
    std::iter::from_fn(move || {
        let a = points[start];
        let mut end = start + 1;
        if end >= points.len() {
            return None;
        }
        while end + 1 < points.len() && end - start < 24 {
            let next = points[end + 1];
            let chord = next.at - a.at;
            let len2 = chord.hypot2();
            if len2 < 1e-8
                || points[start + 1..=end].iter().any(|p| {
                    let t = (p.at - a.at).dot(chord) / len2;
                    !(0.0..=1.0).contains(&t)
                        || (p.at - (a.at + chord * t)).hypot2() > 0.01
                        || (p.width - (a.width + (next.width - a.width) * t)).abs() > 0.25
                })
            {
                break;
            }
            end += 1;
        }
        start = end;
        Some((a, points[end]))
    })
}

fn line(points: &[Sample]) -> String {
    let mut out = String::new();
    let Some(first) = points.first() else {
        return out;
    };
    let _ = write!(out, "{:.2},{:.2} ", first.at.x, first.at.y);
    for (_, p) in segments(points) {
        let _ = write!(out, "{:.2},{:.2} ", p.at.x, p.at.y);
    }
    out
}

// All strips have the same winding so that pen reversals never cut holes.
// Circular joins cover the outer edge when the sample direction changes.
fn outline(points: &[Sample]) -> String {
    let mut path = String::new();
    for (a, b) in segments(points) {
        let diff = b.at - a.at;
        if diff.hypot2() < 1e-12 {
            continue;
        }
        let unit = Vec2::new(-diff.y, diff.x).normalize();
        let (ra, rb) = (a.width / 2., b.width / 2.);
        let (p, q, r, s) = (
            a.at + unit * ra,
            b.at + unit * rb,
            b.at - unit * rb,
            a.at - unit * ra,
        );
        let _ = write!(
            path,
            "M{:.2} {:.2}L{:.2} {:.2}A{rb:.2} {rb:.2} 0 0 0 {:.2} {:.2}L{:.2} {:.2}A{ra:.2} {ra:.2} 0 0 0 {:.2} {:.2}Z",
            p.x, p.y, q.x, q.y, r.x, r.y, s.x, s.y, p.x, p.y
        );
    }
    path
}

fn smooth(v: f64) -> f64 {
    let t = v.clamp(0., 1.);
    t * t * (3. - 2. * t)
}
fn mix(mut n: u64) -> u64 {
    n = (n ^ (n >> 30)).wrapping_mul(0xbf58476d1ce4e5b9);
    n = (n ^ (n >> 27)).wrapping_mul(0x94d049bb133111eb);
    n ^ (n >> 31)
}

fn streak(distance: f64, across: f64) -> f64 {
    let track = mix((across.floor() as i64 as u64).wrapping_add(0x686169726c696e65));
    let noise = |cell: i64| (mix(track ^ (cell as u64)) >> 11) as f64 / 9007199254740992.;
    let at = distance / 40. + noise(-(1 << 40));
    let cell = at.floor() as i64;
    let a = noise(cell);
    a + (noise(cell + 1) - a) * smooth(at - cell as f64)
}

// Sample the tablet's longitudinal ballpoint streaks once, in paper units.
// Vector clip runs keep zoom and PDF export independent of the raster viewport.
fn texture(samples: &[Sample], budget: &mut usize) -> Option<String> {
    let mut bounds = kurbo::Rect::from_center_size(samples.first()?.at, (0., 0.));
    for s in samples {
        bounds = bounds.union(kurbo::Rect::from_center_size(
            s.at,
            (s.width + 2., s.width + 2.),
        ))
    }
    let (left, top) = (bounds.x0.floor() as i32, bounds.y0.floor() as i32);
    let (width, height) = (
        (bounds.x1.ceil() as i32 - left) as usize,
        (bounds.y1.ceil() as i32 - top) as usize,
    );
    if width * height > 8_388_608 || width * height > *budget {
        return None;
    }
    *budget -= width * height;
    let mut mask = vec![0u8; width * height];
    let mut distance = 0.;
    for &[a, b] in samples.array_windows() {
        let d = b.at - a.at;
        let len = d.hypot();
        if len < 1e-6 {
            continue;
        }
        let dir = d / len;
        let r = a.width.max(b.width) / 2.;
        let x0 = ((a.at.x.min(b.at.x) - r - 0.5).ceil() as i32).max(left);
        let x1 = ((a.at.x.max(b.at.x) + r - 0.5).floor() as i32).min(left + width as i32 - 1);
        let y0 = ((a.at.y.min(b.at.y) - r - 0.5).ceil() as i32).max(top);
        let y1 = ((a.at.y.max(b.at.y) + r - 0.5).floor() as i32).min(top + height as i32 - 1);
        *budget =
            budget.checked_sub((x1 - x0 + 1).max(0) as usize * (y1 - y0 + 1).max(0) as usize)?;
        for y in y0..=y1 {
            for x in x0..=x1 {
                let cell = &mut mask[(y - top) as usize * width + (x - left) as usize];
                if *cell != 0 {
                    continue;
                }
                let pos = Point::new(x as f64 + 0.5, y as f64 + 0.5) - a.at;
                let along = pos.dot(dir);
                let t = (along / len).clamp(0., 1.);
                let radius = (a.width + (b.width - a.width) * t) / 2.;
                if (pos - d * t).hypot2() > radius * radius {
                    continue;
                }
                let pressure = a.pressure + (b.pressure - a.pressure) * t;
                let speed = a.speed + (b.speed - a.speed) * t;
                let coverage = (0.55 + 0.45 * smooth(pressure / 0.5))
                    * (1. - 0.15 * smooth((speed - 24.) / 136.));
                if coverage >= 1. || streak(distance + along, dir.cross(pos)) < coverage {
                    *cell = 1;
                }
            }
        }
        distance += len;
    }
    let mut path = String::new();
    for (row, scan) in mask.chunks_exact(width).enumerate() {
        let mut i = 0;
        while i < width {
            if scan[i] == 0 {
                i += 1;
                continue;
            }
            let start = i;
            while i < width && scan[i] == 1 {
                i += 1
            }
            let w = i - start;
            write!(
                path,
                "M{} {}h{w}v1h-{w}z",
                left + start as i32,
                top + row as i32
            )
            .ok()?;
            if path.len() > 2 << 20 {
                return None;
            }
        }
    }
    Some(path)
}
