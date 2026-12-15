//! Reuse immutable vector drawings across zoom levels and viewport crops.
//! PDF pages and raster buffers remain private to each render.
use super::{Document, Page, draw_svg_in, full_bounds, svg_tree};
use anyhow::{Context, Result};
use image::RgbaImage;
use resvg::usvg;
use std::sync::{Arc, Mutex, Weak};

// These bound the source complexity and number of retained drawing trees.
// In particular, skip large embedded captures instead of pinning their data.
const MAX_DRAWINGS: usize = 4;
const SOURCE_BUDGET: usize = 2 << 20;

#[derive(Clone)]
struct Drawing {
    owner: Weak<Document>,
    page: usize,
    source_bytes: usize,
    tree: Arc<usvg::Tree>,
    warning: Option<Arc<str>>,
}

#[derive(Default)]
struct Recent {
    drawings: Vec<Drawing>,
    generation: u64,
}

#[derive(Default)]
pub struct PreviewCache(Mutex<Recent>);

impl PreviewCache {
    pub fn clear(&self) {
        let mut recent = self.0.lock().unwrap();
        recent.generation += 1;
        recent.drawings.clear();
    }

    pub fn forget(&self, document: &Arc<Document>) {
        let key = Arc::downgrade(document);
        let mut recent = self.0.lock().unwrap();
        recent.generation += 1;
        recent.drawings.retain(|d| !d.owner.ptr_eq(&key));
    }

    fn drawing(
        &self,
        doc: &Arc<Document>,
        index: usize,
        page: &Page,
        check: &mut super::Check<'_>,
    ) -> Result<Drawing> {
        let owner = Arc::downgrade(doc);
        let matches = |d: &Drawing| d.page == index && d.owner.ptr_eq(&owner);
        let generation = {
            let mut recent = self.0.lock().unwrap();
            if let Some(at) = recent.drawings.iter().position(matches) {
                let hit = recent.drawings.remove(at);
                recent.drawings.push(hit.clone());
                return Ok(hit);
            }
            recent.generation
        };
        // Do expensive parsing outside the lock. Duplicate work on a rare
        // concurrent miss is preferable to blocking an unrelated visible page.
        let art = doc.artwork(page)?;
        check()?;
        let source_bytes = art.svg.len() + art.images.size();
        let drawing = Drawing {
            owner: owner.clone(),
            page: index,
            source_bytes,
            tree: Arc::new(svg_tree(&art)?),
            warning: (!art.warnings.is_empty()).then(|| Arc::from(art.warnings.join(" "))),
        };
        if source_bytes <= SOURCE_BUDGET {
            let mut recent = self.0.lock().unwrap();
            if recent.generation == generation && !recent.drawings.iter().any(matches) {
                while recent.drawings.len() >= MAX_DRAWINGS
                    || recent
                        .drawings
                        .iter()
                        .map(|d| d.source_bytes)
                        .sum::<usize>()
                        + source_bytes
                        > SOURCE_BUDGET
                {
                    recent.drawings.remove(0);
                }
                recent.drawings.push(drawing.clone());
            }
        }
        Ok(drawing)
    }

    pub fn render(
        &self,
        doc: &Arc<Document>,
        index: usize,
        width: u32,
        region: Option<[u32; 5]>,
    ) -> Result<RgbaImage> {
        Ok(self.render_with_warning(doc, index, width, region)?.0)
    }

    /// Keep missing attachment and markup notices with cached page previews.
    pub fn render_with_warning(
        &self,
        doc: &Arc<Document>,
        index: usize,
        width: u32,
        region: Option<[u32; 5]>,
    ) -> Result<(RgbaImage, Option<Arc<str>>)> {
        self.render_checked(doc, index, width, region, || Ok(()))
    }

    /// Allow an abandoned page to give up its render slot between PDF rendering,
    /// notebook parsing and rasterization of the ink and captures.
    pub fn render_checked(
        &self,
        doc: &Arc<Document>,
        index: usize,
        width: u32,
        region: Option<[u32; 5]>,
        mut check: impl FnMut() -> Result<()>,
    ) -> Result<(RgbaImage, Option<Arc<str>>)> {
        check()?;
        let page = doc.page(index)?;
        let mut raster = doc.renderer();
        let (mut pixels, bounds) = if let Some([height, x, y, w, h]) = region {
            raster.region(page, [width, height], [x, y, w, h])?
        } else {
            let pixels = raster.surface(page, width)?;
            let bounds = full_bounds(&pixels);
            (pixels, bounds)
        };
        let mut warning = None;
        if page.needs_artwork() {
            check()?;
            let drawing = self.drawing(doc, index, page, &mut check)?;
            check()?;
            draw_svg_in(&mut pixels, &drawing.tree, bounds);
            warning = drawing.warning;
        }
        if page.markup.incomplete {
            let message = super::markup::Markup::WARNING;
            warning = Some(match warning {
                Some(first) => format!("{first} {message}").into(),
                None => message.into(),
            });
        }
        let image = RgbaImage::from_raw(pixels.width(), pixels.height(), pixels.take())
            .context("Invalid rendered page")?;
        Ok((image, warning))
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::BTreeMap;

    fn notebook(template: &str) -> Arc<Document> {
        Arc::new(
            Document::open(
                "memo",
                BTreeMap::from([
                    (
                        "memo.content".to_owned(),
                        br#"{"fileType":"notebook","pages":["1","2","3","4","5"]}"#.to_vec(),
                    ),
                    ("memo.pagedata".to_owned(), template.repeat(5).into_bytes()),
                ]),
            )
            .unwrap(),
        )
    }

    #[test]
    fn previews_match_uncached_output_and_follow_the_open_edition() {
        let cache = PreviewCache::default();
        let doc = notebook("P Lines small\n");
        let replacement = notebook("Blank\n");
        let full = doc.render(0, 380).unwrap();
        let first = cache.render(&doc, 0, 380, None).unwrap();
        assert_eq!(full, first);
        let region = [120, 180, 320, 440];
        let scaled = doc.render_region(0, [960, 1280], region).unwrap();
        let area = [1280, 120, 180, 320, 440];
        assert_eq!(scaled, cache.render(&doc, 0, 960, Some(area)).unwrap());
        assert_eq!(cache.0.lock().unwrap().drawings.len(), 1);
        let second = cache.render(&replacement, 0, 380, None).unwrap();
        assert!(second != first);
        assert_eq!(cache.0.lock().unwrap().drawings.len(), 2);
        cache.forget(&doc);
        assert_eq!(cache.0.lock().unwrap().drawings.len(), 1);
        cache.clear();
        assert!(cache.0.lock().unwrap().drawings.is_empty());
        assert_eq!(full, cache.render(&doc, 0, 380, None).unwrap());
        assert!(
            cache
                .render(&doc, 0, 960, Some([1280, 959, 20, 300, 100]))
                .is_err()
        );
    }

    #[test]
    fn cancelled_previews_stop_between_stages_and_can_be_retried() {
        let cache = PreviewCache::default();
        let doc = notebook("P Lines small\n");
        let area = Some([1280, 120, 180, 320, 440]);
        for stop in 1..=4 {
            let mut stage = 0;
            let result = cache.render_checked(&doc, 0, 960, area, || {
                stage += 1;
                anyhow::ensure!(stage != stop, "interrupted");
                Ok(())
            });
            assert_eq!(result.unwrap_err().to_string(), "interrupted");
            if stop < 4 {
                assert!(cache.0.lock().unwrap().drawings.is_empty());
            }
        }
        let image = cache.render(&doc, 0, 960, area).unwrap();
        assert_eq!(image.dimensions(), (320, 440));
        assert_eq!(cache.0.lock().unwrap().drawings.len(), 1);
    }

    #[test]
    fn repeated_parallel_misses_stay_bounded_and_do_not_keep_books_open() {
        let cache = PreviewCache::default();
        let doc = notebook("Blank\n");
        let weak = Arc::downgrade(&doc);
        std::thread::scope(|threads| {
            for i in 0..8 {
                let cache = &cache;
                let doc = &doc;
                threads.spawn(move || {
                    for page in 0..5 {
                        let image = cache.render(doc, page, 152 + i, None).unwrap();
                        assert_eq!(image.width(), 152 + i);
                    }
                });
            }
        });
        assert!(cache.0.lock().unwrap().drawings.len() <= MAX_DRAWINGS);
        drop(doc);
        assert!(weak.upgrade().is_none());
    }
}
