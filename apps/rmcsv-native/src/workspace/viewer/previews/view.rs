//! Paint the best available image while a sharper page or region is in flight.
use super::*;

fn needs_detail(width: f32, height: f32, scale: f32) -> bool {
    width * height * scale * scale > 6_000_000. || width.max(height) * scale > 6144.
}

impl Workspace {
    pub(in crate::workspace) fn preview(
        &mut self,
        doc: Arc<Book>,
        index: usize,
        width: f32,
        height: f32,
        w: &mut Window,
        cx: &mut Cx,
    ) -> Div {
        let mut base = row()
            .justify_center()
            .flex_shrink_0()
            .w(px(width))
            .h(px(height))
            .overflow_hidden()
            .bg(rgb(0xffffff));
        let Some(page) = doc.pages.get(index) else {
            return base;
        };
        let scale = w.scale_factor();
        let use_detail = needs_detail(width, height, scale);
        let scale = if use_detail {
            base = base.relative();
            scale.min(2048. / width.max(height))
        } else {
            scale
        };
        let pixel_width = (((width.min(height * (page.width / page.height) as f32) * scale).ceil()
            as u32)
            .clamp(32, 8192))
        .next_multiple_of(32);
        // Share the byte budget across all visible grid cells, including
        // heavily cropped sheets. The reader keeps its full detail resolution.
        let slots = self.previews.grid_slots;
        let max_width = (MAX_PREVIEW_BYTES / 4)
            .checked_div(slots)
            .map(|area| ((area as f64 * page.width / page.height).sqrt() as u32).max(1))
            .unwrap_or(u32::MAX);
        let pixel_width = page.render_width(pixel_width.min(max_width));
        let detail = use_detail.then(|| self.detail_layer(doc.clone(), index, cx));
        let ptr = Arc::as_ptr(&doc) as usize;
        let key = (ptr, index, Raster::Whole(pixel_width));
        let cache = &mut self.previews;
        cache.stamp += 1;
        if let Some(entry) = cache.frames.get_mut(&key) {
            entry.seen = cache.stamp;
            return match &entry.image {
                Ok(frame) => base
                    .child(
                        img(frame.clone())
                            .size_full()
                            .object_fit(ObjectFit::Contain),
                    )
                    .children(detail),
                Err(error) => base.child(
                    column()
                        .items_center()
                        .gap(px(6.))
                        .mx(px(8.))
                        .when(width >= 160. && height >= 100., |s| {
                            s.child(
                                div()
                                    .text_size(px(12.))
                                    .text_color(rgb(0x972630))
                                    .child(error.clone()),
                            )
                        })
                        .child(
                            button(("retry-preview", index), "Retry", true, self.palette)
                                .aria_description(error.clone())
                                .on_click(cx.listener(move |s, _, _, cx| {
                                    cx.stop_propagation();
                                    s.previews.retry(ptr, index);
                                    cx.notify();
                                })),
                        ),
                ),
            };
        }
        // Only inspect other resolutions of this page. A contact sheet
        // can need hundreds of these lookups per paint during a resize.
        let fallback = cache
            .variants
            .get(&(ptr, index))
            .into_iter()
            .flatten()
            .filter_map(|&raster| {
                let Raster::Whole(n) = raster else {
                    return None;
                };
                cache
                    .frames
                    .get(&(ptr, index, raster))?
                    .image
                    .is_ok()
                    .then_some(n)
            })
            .min_by_key(|&n| (n < pixel_width, n.abs_diff(pixel_width)));
        if let Some(n) = fallback
            && let Some(entry) = cache.frames.get_mut(&(ptr, index, Raster::Whole(n)))
            && let Ok(f) = &entry.image
        {
            entry.seen = cache.stamp;
            base = base
                .child(img(f.clone()).size_full().object_fit(ObjectFit::Contain))
                .children(detail);
            if (n >= pixel_width && n <= max_width.min(pixel_width * 3 / 2))
                || (self
                    .reader
                    .as_ref()
                    .is_some_and(|r| r.preview_settle.is_some())
                    && self.picker.is_none()
                    && !self.editing)
            {
                return base;
            }
        }
        self.request_preview(doc, key, cx);
        base
    }

    pub(in crate::workspace::viewer) fn retry_detail(
        &self,
        w: &Window,
        cx: &mut Cx,
    ) -> Option<Stateful<Div>> {
        let reader = self.reader.as_ref()?;
        let index = reader.page;
        let (width, height) = reader.layout.page_size(reader.doc.pages.get(index)?);
        if !needs_detail(width, height, w.scale_factor()) {
            return None;
        }
        let doc = Arc::as_ptr(&reader.doc) as usize;
        let cache = &self.previews;
        let variants = cache.variants.get(&(doc, index))?;
        let error = variants.iter().find_map(|&kind| {
            if !matches!(kind, Raster::Detail(_)) {
                return None;
            }
            cache.frames.get(&(doc, index, kind))?.image.as_ref().err()
        })?;
        let palette = Palette {
            text: self.palette.warning,
            ..self.palette
        };
        Some(
            glyph(
                "retry-detail",
                "CircleAlert",
                "Retry high-resolution preview",
                palette,
            )
            .aria_description(error.clone())
            .on_click(cx.listener(move |s, _, _, cx| {
                s.previews.retry(doc, index);
                cx.notify();
            })),
        )
    }

    fn detail_layer(&self, doc: Arc<Book>, index: usize, cx: &Cx) -> impl IntoElement + use<> {
        let owner = cx.weak_entity();
        canvas(
            move |page, w, cx| {
                let region = Region::visible(page, w)?;
                owner
                    .update(cx, |s, cx| {
                        let id = Arc::as_ptr(&doc) as usize;
                        let (image, request) = s.previews.detail(id, index, region);
                        if request
                            && s.reader
                                .as_ref()
                                .is_some_and(|r| r.preview_settle.is_none())
                        {
                            s.request_preview(doc, (id, index, Raster::Detail(region)), cx);
                        }
                        image
                    })
                    .ok()
                    .flatten()
            },
            |page, detail, w, _| {
                if let Some((region, image)) = detail {
                    let area = region.bounds(page);
                    let _ = w.paint_image(area, area, Corners::default(), image, 0, false);
                }
            },
        )
        .absolute()
        .inset_0()
    }
}
