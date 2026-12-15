//! Bound offscreen layers when rendering a small viewport of a zoomed page.
//!
//! A capture is an image inside a clipping group. At high zoom the image
//! may cover tens of millions of pixels even when only one corner is visible.
//! Use the normal renderer for ordinary scenes. For oversized layers in the
//! notebook SVG dialect, isolate only their intersection with the viewport.
use resvg::{
    tiny_skia::{self, FillRule, Mask, Pixmap, PixmapPaint, Transform},
    usvg::{self, Group, Node},
};

pub(super) fn render(pix: &mut Pixmap, tree: &usvg::Tree, transform: Transform) {
    let limit = (pix.width() as f32 * pix.height() as f32).max(512. * 512.);
    if needs_crop(tree.root(), transform, limit) {
        draw_children(tree.root(), transform, pix, limit);
    } else {
        resvg::render(tree, transform, &mut pix.as_mut());
    }
}

fn needs_crop(group: &Group, parent: Transform, limit: f32) -> bool {
    group.children().iter().any(|node| {
        let Node::Group(child) = node else {
            return false;
        };
        let transform = parent.pre_concat(child.transform());
        let Some(bounds) = child.layer_bounding_box().transform(transform) else {
            return false;
        };
        bounds.width() * bounds.height() > limit
            && (child.should_isolate() || needs_crop(child, transform, limit))
    })
}

fn draw_children(group: &Group, parent: Transform, target: &mut Pixmap, limit: f32) {
    for node in group.children() {
        if let Node::Group(child) = node {
            let transform = parent.pre_concat(child.transform());
            let Some(bounds) = child.layer_bounding_box().transform(transform) else {
                continue;
            };
            if bounds.right() < -2.
                || bounds.bottom() < -2.
                || bounds.left() > target.width() as f32 + 2.
                || bounds.top() > target.height() as f32 + 2.
            {
                continue;
            }
            if bounds.width() * bounds.height() > limit {
                if !child.should_isolate() {
                    // Leave matrix chains around images intact. Repositioning
                    // an individual image would round its scaled coordinates.
                    if needs_crop(child, transform, limit) {
                        draw_children(child, transform, target, limit);
                        continue;
                    }
                } else if draw_layer(child, transform, bounds, target, limit).is_some() {
                    continue;
                }
            }
        }
        // A line can have zero geometric area while its stroke is visible.
        // render_node skips those paths. Draw the solid strokes used for
        // notebook rules, handwriting and PDF marks in parent coordinates.
        if let Node::Path(path) = node
            && path.is_visible()
            && (path.fill().is_none() || path.data().bounds().to_non_zero_rect().is_none())
            && let Some(stroke) = path.stroke()
            && let usvg::Paint::Color(color) = stroke.paint()
        {
            let mut paint = tiny_skia::Paint {
                anti_alias: path.rendering_mode().use_shape_antialiasing(),
                ..Default::default()
            };
            paint.set_color_rgba8(color.red, color.green, color.blue, stroke.opacity().to_u8());
            target.stroke_path(path.data(), &paint, &stroke.to_tiny_skia(), parent, None);
            continue;
        }
        // render_node translates to a standalone origin. Here a node keeps
        // its position inside the parent, including any outer transforms.
        if let Some(bounds) = node.abs_layer_bounding_box() {
            let placed = parent.pre_translate(bounds.x(), bounds.y());
            resvg::render_node(node, placed, &mut target.as_mut());
        }
    }
}

fn draw_layer(
    group: &Group,
    transform: Transform,
    bounds: tiny_skia::NonZeroRect,
    target: &mut Pixmap,
    limit: f32,
) -> Option<()> {
    if group.mask().is_some() || !group.filters().is_empty() {
        return None;
    }
    let blend_mode = match group.blend_mode() {
        usvg::BlendMode::Normal => tiny_skia::BlendMode::SourceOver,
        usvg::BlendMode::Darken => tiny_skia::BlendMode::Darken,
        _ => return None,
    };
    // Leave room for antialiasing, but never allocate outside the output.
    let x = (bounds.left().floor() - 2.).max(0.);
    let y = (bounds.top().floor() - 2.).max(0.);
    let right = (bounds.right().ceil() + 2.).min(target.width() as f32);
    let bottom = (bounds.bottom().ceil() + 2.).min(target.height() as f32);
    if x >= right || y >= bottom {
        return Some(());
    }
    let (w, h) = ((right - x) as u32, (bottom - y) as u32);
    let local = transform.post_translate(-x, -y);
    let mask = if let Some(clip) = group.clip_path() {
        // Clipped captures, erasers and textured pen strokes all use one
        // shape. Delegate any other clip structure to the full SVG renderer.
        let [Node::Path(path)] = clip.root().children() else {
            return None;
        };
        if clip.clip_path().is_some() || !path.is_visible() {
            return None;
        }
        let rule = match path.fill()?.rule() {
            usvg::FillRule::EvenOdd => FillRule::EvenOdd,
            usvg::FillRule::NonZero => FillRule::Winding,
        };
        let mut mask = Mask::new(w, h)?;
        mask.fill_path(
            path.data(),
            rule,
            path.rendering_mode().use_shape_antialiasing(),
            local.pre_concat(clip.transform()),
        );
        // A crop can be entirely inside an erasure or outside a capture.
        // Avoid decoding hidden images or allocating a colour layer.
        if mask.data().iter().all(|v| *v == 0) {
            return Some(());
        }
        Some(mask)
    } else {
        None
    };
    let mut layer = Pixmap::new(w, h)?;
    draw_children(group, local, &mut layer, limit);
    if let Some(mask) = mask {
        layer.apply_mask(&mask);
    }
    let paint = PixmapPaint {
        opacity: group.opacity().get(),
        blend_mode,
        ..Default::default()
    };
    target.draw_pixmap(
        x as i32,
        y as i32,
        layer.as_ref(),
        &paint,
        Transform::identity(),
        None,
    );
    Some(())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn sample(content: &str) -> usvg::Tree {
        let svg = format!(
            r##"<svg xmlns="http://www.w3.org/2000/svg" width="1600" height="1800">
            <rect width="1600" height="1800" fill="#88beee"/>
            <g transform="translate(40,20)">{content}</g>
            <path d="M0 420L1500 500" stroke="black" stroke-width="3"/>
        </svg>"##
        );
        usvg::Tree::from_str(&svg, &usvg::Options::default()).unwrap()
    }

    fn compare(tree: &usvg::Tree, transform: Transform) {
        let mut expected = Pixmap::new(275, 186).unwrap();
        let mut image = expected.clone();
        assert!(needs_crop(tree.root(), transform, 512. * 512.));
        resvg::render(tree, transform, &mut expected.as_mut());
        render(&mut image, tree, transform);
        // Polygon clipping moves the scan conversion origin. At 4x4
        // supersampling one coverage sample may differ on a diagonal edge.
        let mut changed = 0;
        for (i, (actual, original)) in image.pixels().iter().zip(expected.pixels()).enumerate() {
            if actual == original {
                continue;
            }
            changed += 1;
            let x = (i % image.width() as usize) as u32;
            let y = (i / image.width() as usize) as u32;
            let edge = (y.saturating_sub(1)..=y + 1).any(|py| {
                (x.saturating_sub(1)..=x + 1)
                    .any(|px| expected.pixel(px, py).is_some_and(|p| p != *original))
            });
            assert!(edge, "flat area changed at {x},{y}");
            assert_eq!(actual.alpha(), original.alpha());
            assert!(
                actual.red().abs_diff(original.red()) <= 16
                    && actual.green().abs_diff(original.green()) <= 16
                    && actual.blue().abs_diff(original.blue()) <= 16,
                "pixel {x},{y} at {transform:?}"
            );
        }
        assert!(
            changed * 1000 <= image.pixels().len(),
            "many pixels changed at {transform:?}"
        );
    }

    #[test]
    fn oversized_eraser_and_highlighter_match_unbounded_render() {
        let tree = sample(
            r##"
            <clipPath id="erase"><path clip-rule="evenodd" d="M0 0H1300V1400H0Z M300 150H580V650H300Z"/></clipPath>
            <g style="mix-blend-mode:darken">
              <g clip-path="url(#erase)">
                <rect x="100" y="30" width="1200" height="1300" fill="#ffaa01"/>
                <path d="M20 20L1400 1260" stroke="blue" stroke-width="16"/>
              </g>
            </g>
            <g opacity="0.6">
              <rect width="1150" height="1120" fill="purple"/>
              <path d="M20 1220L1500 10" stroke="red" stroke-width="12"/>
            </g>"##,
        );
        for (x, y) in [
            (0., 0.),
            (-240., -350.),
            (-480., -500.),
            (-1160., -924.),
            (-1410., -1200.),
        ] {
            compare(&tree, Transform::from_translate(x, y));
        }
    }

    #[test]
    fn horizontal_and_vertical_strokes_survive_clipped_groups() {
        let tree = sample(
            r##"
            <clipPath id="edge"><path d="M0 0H1280V1280H0Z"/></clipPath>
            <g clip-path="url(#edge)">
              <rect width="1400" height="1400" fill="white"/>
              <path d="M137 0V1220" stroke="black" stroke-width="8"/>
              <path d="M0 267H1330" fill="none" stroke="red" stroke-width="6"/>
            </g>
            <path d="M111 0V1600" stroke="blue" stroke-width="4"/>
            <path d="M0 234H1450" fill="none" stroke="purple" stroke-width="4"/>
        "##,
        );
        let transform = Transform::from_translate(-50., -180.);
        compare(&tree, transform);
        let mut pixels = Pixmap::new(275, 186).unwrap();
        render(&mut pixels, &tree, transform);
        for (x, y, rgba) in [
            (127, 25, [0, 0, 0, 255]),
            (170, 107, [255, 0, 0, 255]),
            (101, 25, [0, 0, 255, 255]),
            (170, 74, [128, 0, 128, 255]),
        ] {
            let pixel = pixels.pixel(x, y).unwrap();
            assert_eq!(
                [pixel.red(), pixel.green(), pixel.blue(), pixel.alpha()],
                rgba
            );
        }
    }

    #[test]
    fn partial_clip_and_mirrored_content_keep_their_position() {
        let tree = sample(
            r##"
            <clipPath id="cut"><polygon points="150,230 780,190 844,856 240,889"/></clipPath>
            <g clip-path="url(#cut)">
              <g transform="matrix(-1500 0 0 1100 1330 20)">
                <rect width="1" height="1" fill="green"/>
                <rect width=".48" height=".75" fill="orange"/>
              </g>
            </g>"##,
        );
        for (x, y) in [
            (0., 0.),
            (-150., -140.),
            (-630., -350.),
            (-600., -810.),
            (-1400., -1300.),
        ] {
            compare(&tree, Transform::from_translate(x, y));
        }
    }
}
