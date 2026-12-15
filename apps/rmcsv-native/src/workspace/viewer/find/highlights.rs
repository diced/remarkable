use super::*;

pub(super) struct PageMatch<'a> {
    pub excerpt: &'a handwriting::Excerpt,
    pub suffix: &'static str,
    pub anchor: Option<Point<f32>>,
}

fn center(&[x, y, width, height]: &[f32; 4]) -> Point<f32> {
    point(x + width * 0.5, y + height * 0.5)
}

pub(in crate::workspace::viewer) fn ink_anchor(hit: &handwriting::Hit) -> Point<f32> {
    hit.boxes.first().map(center).unwrap_or(point(0.5, hit.y))
}

impl Find {
    fn ink_on(&self, page: usize) -> Option<&handwriting::Hit> {
        let hits = &self.ink.progress.hits;
        let i = hits.binary_search_by_key(&page, |h| h.page).ok()?;
        Some(&hits[i])
    }

    fn text_on(&self, page: usize) -> Option<&index::Hit> {
        let hits = &self.results.as_ref()?.hits;
        let i = hits.binary_search_by_key(&page, |h| h.page).ok()?;
        Some(&hits[i])
    }

    // Show one excerpt per page, preferring exact readings. Both kinds of
    // match still appear on the paper even when one wins the sidebar row.
    pub(super) fn match_on(&self, page: usize) -> Option<PageMatch<'_>> {
        let ink = self.ink_on(page);
        if ink.is_none_or(|h| h.approximate)
            && let Some(hit) = self.text_on(page)
        {
            return Some(PageMatch {
                excerpt: &hit.excerpt,
                suffix: "",
                anchor: hit.boxes.first().map(center),
            });
        }
        ink.map(|hit| PageMatch {
            excerpt: &hit.excerpt,
            suffix: if hit.approximate {
                " · Possible match"
            } else {
                " · Handwriting"
            },
            anchor: Some(ink_anchor(hit)),
        })
    }
}

impl Reader {
    pub(in crate::workspace::viewer) fn highlights(
        &self,
        page: usize,
    ) -> Option<impl IntoElement + use<>> {
        let find = self.find.as_ref();
        let ink = find
            .and_then(|f| f.ink_on(page))
            .or_else(|| self.quick_match.as_deref().filter(|h| h.page == page));
        let text = find.and_then(|f| f.text_on(page));
        let mut boxes = Vec::new();
        if let Some(hit) = ink {
            boxes.extend_from_slice(&hit.boxes);
        }
        if let Some(hit) = text {
            boxes.extend_from_slice(&hit.boxes);
        }
        if boxes.is_empty() {
            return None;
        }

        // Overlay the final page bounds, independently of the preview raster
        // and any zoomed detail tiles. One canvas has no hit targets or layout.
        Some(
            canvas(
                |_, _, _| (),
                move |sheet, (), w, _| {
                    let visible = sheet.intersect(&w.content_mask().bounds);
                    for [x, y, width, height] in boxes {
                        let rect = Bounds::new(
                            sheet.origin + point(sheet.size.width * x, sheet.size.height * y),
                            size(sheet.size.width * width, sheet.size.height * height),
                        )
                        .dilate(px(2.));
                        if rect.intersects(&visible) {
                            w.paint_quad(quad(
                                rect,
                                px(3.),
                                rgba(0xffcf403e),
                                px(1.25),
                                rgba(0xc57800da),
                                Default::default(),
                            ));
                        }
                    }
                },
            )
            .absolute()
            .inset_0(),
        )
    }
}
