use gpui::{Bounds, Pixels, Window, point, px, size};

// A large page always has a small overview. Overlay just the visible portion
// at display resolution. Rounding outwards reuses the same image while panning.
#[derive(Clone, Copy, Eq, PartialEq, Hash)]
pub(super) struct Region {
    pub(super) full: [u32; 2],
    pub(super) rect: [u32; 4],
}

impl Region {
    pub(super) fn visible(page: Bounds<Pixels>, w: &Window) -> Option<Self> {
        let visible = page.intersect(&w.content_mask().bounds);
        if visible.size.width < px(1.) || visible.size.height < px(1.) {
            return None;
        }
        let pw = f32::from(page.size.width);
        let ph = f32::from(page.size.height);
        // Keep the virtual page size stable while it enters or leaves the
        // viewport. Only the snapped source rectangle should move on scroll.
        let viewport = w.viewport_size();
        let vw = pw.min(f32::from(viewport.width));
        let vh = ph.min(f32::from(viewport.height));
        let scale = w
            .scale_factor()
            .min((8_000_000. / (vw * vh)).sqrt())
            .min(7168. / vw.max(vh))
            .min(1_048_576. / pw.max(ph));
        let axis = |size: f32, start: Pixels, end: Pixels| {
            const STEP: u32 = 256;
            let total = (size * scale).round().max(1.) as u32;
            let first = (f32::from(start) * scale) as u32 / STEP * STEP;
            let limit = ((f32::from(end) * scale).ceil() as u32)
                .next_multiple_of(STEP)
                .min(total);
            (total, first, limit.saturating_sub(first))
        };
        let (width, x, dx) = axis(
            pw,
            visible.left() - page.left(),
            visible.right() - page.left(),
        );
        let (height, y, dy) = axis(
            ph,
            visible.top() - page.top(),
            visible.bottom() - page.top(),
        );
        (dx > 0 && dy > 0).then_some(Self {
            full: [width, height],
            rect: [x, y, dx, dy],
        })
    }

    pub(super) fn area(self) -> u32 {
        self.rect[2] * self.rect[3]
    }

    pub(super) fn overlap(self, other: Self) -> u32 {
        if self.full != other.full {
            return 0;
        }
        let [x, y, w, h] = self.rect;
        let [a, b, u, v] = other.rect;
        (x + w).min(a + u).saturating_sub(x.max(a)) * (y + h).min(b + v).saturating_sub(y.max(b))
    }

    pub(super) fn bounds(self, page: Bounds<Pixels>) -> Bounds<Pixels> {
        let [left, top, width, height] = self.rect;
        let sx = page.size.width / self.full[0] as f32;
        let sy = page.size.height / self.full[1] as f32;
        Bounds::new(
            page.origin + point(sx * left as f32, sy * top as f32),
            size(sx * width as f32, sy * height as f32),
        )
    }
}
