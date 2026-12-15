//! Recognition uses only visible pen marks. No PDF, template, typed text or
//! captured image content is passed to the platform recognizer.
use super::{Document, PT, Pass};
use anyhow::{Context, Result};
use sha2::{Digest, Sha256};

/// An 8-bit grayscale strip. All vertical positions are fractions of the sheet,
/// measured from its top. Keep line centers in [keep_top, keep_bottom).
#[cfg(target_os = "macos")]
pub struct InkTile {
    pub width: u32,
    pub height: u32,
    pub gray: Vec<u8>,
    pub top: f32,
    pub span: f32,
    pub keep_top: f32,
    pub keep_bottom: f32,
}

/// Windows recognizes complete pen trajectories in native paper coordinates.
#[cfg(windows)]
pub struct InkTile {
    pub strokes: Vec<Vec<[f32; 2]>>,
    pub width: f32,
    pub height: f32,
}

impl Document {
    pub fn has_handwriting_candidates(&self) -> bool {
        self.pages.iter().any(|page| page.geometry.has_ink)
    }

    /// An unreadable scene is distinct from a blank sheet. Never cache a
    /// damaged notebook as a complete search result.
    pub fn ink_fingerprint(&self, index: usize) -> Result<Option<[u8; 32]>> {
        let page = self.page(index)?;
        let geo = &page.geometry;
        if !geo.has_ink {
            return Ok(None);
        }
        let mut hash = Sha256::new();
        hash.update(b"rmcsv-ink-v1");
        hash.update([page.source.is_some() as u8, geo.legacy_landscape as u8]);
        for n in [
            geo.base.0,
            geo.base.1,
            geo.size.0,
            geo.size.1,
            geo.left,
            geo.top,
            page.width,
            page.height,
        ] {
            hash.update(n.to_le_bytes());
        }
        let bytes = page
            .scene
            .as_ref()
            .and_then(|path| self.files.get(path))
            .context("Missing page data")?;
        hash.update(bytes);
        Ok(Some(hash.finalize().into()))
    }

    /// Return false for pages we cannot safely recognize. A fully erased page
    /// can complete without emitting any tiles.
    pub fn visit_ink(
        &self,
        index: usize,
        mut check: impl FnMut() -> Result<()>,
        mut emit: impl FnMut(InkTile) -> Result<()>,
    ) -> Result<bool> {
        check()?;
        let page = self.page(index)?;
        let geo = &page.geometry;
        let Some(path) = &page.scene else {
            return Ok(true);
        };
        if !geo.has_ink {
            return Ok(true);
        }
        let (w, h) = (page.width / PT, page.height / PT);
        if !(1.0..=8192.).contains(&w) || !(1.0..=65536.).contains(&h) || w * h > 100_000_000. {
            return Ok(false);
        }
        let mut pass = Pass::new(
            geo.base,
            page.source.is_some(),
            geo.legacy_landscape,
            Some((self, page)),
        );
        pass.ink_only = true;
        pass.texture_budget = 0;
        #[cfg(windows)]
        {
            pass.strokes = Some(Vec::new());
        }
        let content = pass.run(&self.files[path])?;
        check()?;
        if !pass.warnings.is_empty() {
            return Ok(false);
        }
        #[cfg(windows)]
        {
            if pass.captures != 0 || !content.is_empty() {
                return Ok(false);
            }
            let Some(strokes) = pass.strokes else {
                return Ok(false);
            };
            if !strokes.is_empty() {
                emit(InkTile {
                    strokes,
                    width: w as f32,
                    height: h as f32,
                })?;
            }
        }
        #[cfg(target_os = "macos")]
        {
            use super::super::{draw_svg_in, svg_tree};
            use resvg::tiny_skia::{Color, Pixmap};

            // Keep normal notebooks at their native density. Rasterize only
            // one strip at a time, with context on both sides of each seam.
            const STRIDE: u32 = 2048;
            const MARGIN: u32 = 80;
            let scale = (2560. / w).min(1.);
            let width = (w * scale).round() as u32;
            let height = (h * scale).round().max(1.) as u32;
            let fraction = |row: u32| row as f32 / height as f32;
            let tree = svg_tree(&pass.sheet(page, "", &content))?;
            drop(content);
            let mut start = 0;
            while start < height {
                check()?;
                let end = if height - start <= STRIDE + MARGIN {
                    height
                } else {
                    start + STRIDE
                };
                let top = start.saturating_sub(MARGIN);
                let rows = (end + MARGIN).min(height) - top;
                let mut pix = Pixmap::new(width, rows).context("Invalid ink strip size")?;
                pix.fill(Color::WHITE);
                draw_svg_in(
                    &mut pix,
                    &tree,
                    [0., -f64::from(top), f64::from(width), f64::from(height)],
                );
                check()?;
                // Only black and white inks remain, so all RGB channels agree.
                let gray: Vec<u8> = pix.pixels().iter().map(|p| p.red()).collect();
                drop(pix);
                if gray.iter().any(|&v| v < 255) {
                    emit(InkTile {
                        width,
                        height: rows,
                        gray,
                        top: fraction(top),
                        span: fraction(rows),
                        keep_top: fraction(start),
                        keep_bottom: fraction(end),
                    })?;
                }
                start = end;
            }
        }
        Ok(true)
    }
}
