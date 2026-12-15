//! Stroke and subtract erasers as nonzero polygon regions. This retains
//! vector clipping when a pen crosses itself or two erasures overlap.
use anyhow::{Context, Result, ensure};
use i_overlay::{
    core::{fill_rule::FillRule, overlay_rule::OverlayRule},
    float::single::SingleFloatOverlay,
    mesh::{
        stroke::offset::StrokeOffset,
        style::{LineCap, LineJoin, StrokeStyle},
    },
};
use std::{f64::consts::TAU, fmt::Write};

pub(super) struct Path(Vec<Vec<[f64; 2]>>);

impl Path {
    pub fn viewport([x, y, w, h]: [f64; 4]) -> Self {
        Self(vec![vec![[x, y], [x + w, y], [x + w, y + h], [x, y + h]]])
    }

    pub fn eraser(
        points: impl Iterator<Item = kurbo::Point>,
        width: f64,
        area: bool,
    ) -> Result<Self> {
        let mut points: Vec<_> = points.map(|p| [p.x, p.y]).collect();
        points.dedup();
        let &[x, y] = points.first().context("Missing eraser position")?;
        ensure!(
            points.iter().flatten().all(|v| v.is_finite()),
            "Invalid eraser path"
        );
        if points.len() == 1 {
            let ring = (0..48)
                .map(|i| {
                    let (s, c) = (TAU * f64::from(i) / 48.).sin_cos();
                    [x + width * c / 2., y + width * s / 2.]
                })
                .collect();
            return Ok(Self(vec![ring]));
        }
        if area {
            return Ok(Self(vec![points]));
        }
        let style = StrokeStyle::new(width)
            .start_cap(LineCap::Round(TAU / 48.))
            .end_cap(LineCap::Round(TAU / 48.))
            .line_join(LineJoin::Round(TAU / 48.));
        let polygons = points.stroke(style, false);
        Ok(Self(polygons.into_iter().flatten().collect()))
    }

    pub fn subtract(&self, cut: &Self) -> Result<Self> {
        if self.0.is_empty() {
            return Ok(Self(Vec::new()));
        }
        let shapes = self
            .0
            .overlay(&cut.0, OverlayRule::Difference, FillRule::NonZero);
        let paths: Vec<_> = shapes.into_iter().flatten().collect();
        ensure!(
            paths.iter().map(Vec::len).sum::<usize>() <= 2_000_000,
            "Oversized eraser path"
        );
        Ok(Self(paths))
    }

    pub fn svg(&self) -> String {
        let mut result = String::new();
        for contour in &self.0 {
            for (i, [x, y]) in contour.iter().enumerate() {
                let command = if i == 0 { 'M' } else { 'L' };
                let _ = write!(result, "{command}{x:.2} {y:.2}");
            }
            result.push('Z');
        }
        result
    }
}
