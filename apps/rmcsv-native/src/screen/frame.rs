//! Prepare only changed tiles off the window thread. Retain the source
//! snapshot so positions, cursor, and cached GPUI images always agree.
use gpui::*;
use rmcsv_core::screen::{Phase, Snapshot};
use std::sync::Arc;
use tokio::runtime::Handle;

#[derive(Clone, Default)]
pub(super) struct Frame {
    pub snapshot: Snapshot,
    images: Arc<[Arc<RenderImage>]>,
}

impl Frame {
    pub(super) fn status(phase: Phase) -> Self {
        Self {
            snapshot: Snapshot {
                phase,
                display: None,
            },
            ..Default::default()
        }
    }

    pub(super) async fn prepare(
        self,
        snapshot: Snapshot,
        runtime: &Handle,
    ) -> Result<Self, tokio::task::JoinError> {
        let Some(next) = &snapshot.display else {
            return Ok(Self::status(snapshot.phase));
        };
        if self
            .snapshot
            .display
            .as_ref()
            .is_some_and(|old| Arc::ptr_eq(&old.tiles, &next.tiles))
        {
            // A moving cursor reuses the entire image set.
            return Ok(Self {
                snapshot,
                images: self.images,
            });
        }
        let tiles = next.tiles.clone();
        let images = runtime
            .spawn_blocking(move || {
                let previous = self.snapshot.display.as_ref();
                tiles
                    .iter()
                    .enumerate()
                    .map(|(i, tile)| {
                        if let Some(old) = previous.and_then(|frame| frame.tiles.get(i))
                            && Arc::ptr_eq(&old.image, &tile.image)
                        {
                            self.images[i].clone()
                        } else {
                            Arc::new(RenderImage::new([image::Frame::new((*tile.image).clone())]))
                        }
                    })
                    .collect()
            })
            .await?;
        Ok(Self { snapshot, images })
    }

    pub(super) fn replace(&mut self, next: Self, window: &mut Window) {
        if !Arc::ptr_eq(&self.images, &next.images) {
            for (i, image) in self.images.iter().enumerate() {
                if !next
                    .images
                    .get(i)
                    .is_some_and(|other| Arc::ptr_eq(image, other))
                {
                    let _ = window.drop_image(image.clone());
                }
            }
        }
        *self = next;
    }

    pub(super) fn release(&self, cx: &mut App) {
        for image in self.images.iter() {
            cx.drop_image(image.clone(), None);
        }
    }

    pub(super) fn paint(&self, bounds: Bounds<Pixels>, window: &mut Window) {
        let Some(display) = &self.snapshot.display else {
            return;
        };
        let scale = (f32::from(bounds.size.width) / display.width as f32)
            .min(f32::from(bounds.size.height) / display.height as f32);
        let x0 = bounds.origin.x + (bounds.size.width - px(display.width as f32 * scale)) / 2.;
        let y0 = bounds.origin.y + (bounds.size.height - px(display.height as f32 * scale)) / 2.;
        let at = |x: usize, y: usize| point(x0 + px(x as f32 * scale), y0 + px(y as f32 * scale));
        for (tile, image) in display.tiles.iter().zip(self.images.iter()) {
            let extent = image.size(0);
            let origin = at(tile.x, tile.y);
            let end = at(
                tile.x + extent.width.0 as usize,
                tile.y + extent.height.0 as usize,
            );
            let rect = Bounds::from_corners(origin, end);
            let _ = window.paint_image(rect, rect, Default::default(), image.clone(), 0, false);
        }
        if let Some((x, y)) = display.pen {
            let dot = Bounds::new(at(x, y) - point(px(4.), px(4.)), size(px(8.), px(8.)));
            window.paint_quad(quad(
                dot,
                px(4.),
                rgb(0xe4473a),
                px(1.),
                rgb(0xffffff),
                Default::default(),
            ));
        }
    }
}
