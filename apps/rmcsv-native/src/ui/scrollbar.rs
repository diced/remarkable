//! A uniform list knows its actual scroll extent only after layout. Read
//! those bounds in prepaint, including after wheel input or a resize.
use super::*;

pub fn scroll_list(
    id: &'static str,
    list: UniformList,
    handle: &UniformListScrollHandle,
    p: Palette,
) -> Div {
    column()
        .relative()
        .child(list.track_scroll(handle).size_full())
        .child(scrollbar(id, handle.0.borrow().base_handle.clone(), p))
}

fn scrollbar(id: &'static str, handle: ScrollHandle, p: Palette) -> impl IntoElement {
    canvas(
        move |_, w, cx| {
            let view = handle.bounds();
            let max = handle.max_offset().y;
            let height = view.size.height;
            if max <= px(0.) || height < px(40.) {
                return None;
            }
            let track = Bounds::new(
                point(view.right() - px(10.), view.top() + px(3.)),
                size(px(10.), height - px(6.)),
            );
            let len = (track.size.height * (height / (height + max))).max(px(25.));
            let travel = track.size.height - len;
            let top = track.top() + travel * (-handle.offset().y / max).clamp(0., 1.);
            let hit = w.insert_hitbox(track, HitboxBehavior::BlockMouseExceptScroll);
            let drag = w.use_keyed_state(id, cx, |_, _| None::<Pixels>);
            Some((handle, hit, top, len, max, travel, drag))
        },
        move |_, metrics, w, cx| {
            let Some((handle, hit, top, len, max, travel, drag)) = metrics else {
                return;
            };
            let hovered = hit.is_hovered(w);
            let active = hovered || drag.read(cx).is_some();
            let width = if active { px(7.) } else { px(4.) };
            let rect = Bounds::new(point(hit.center().x - width / 2., top), size(width, len));
            let color = Hsla::from(rgb(p.muted)).opacity(if active { 0.85 } else { 0.45 });
            w.paint_quad(fill(rect, color).corner_radii(width / 2.));

            let start = hit.top();
            let scroll = move |y: Pixels, offset: Pixels, w: &mut Window| {
                let fraction = ((y - start - offset) / travel).clamp(0., 1.);
                let next = point(handle.offset().x, -max * fraction);
                if next != handle.offset() {
                    handle.set_offset(next);
                    w.refresh();
                }
            };
            let grab = drag.clone();
            let click = scroll.clone();
            let area = hit.clone();
            w.on_mouse_event(move |e: &MouseDownEvent, phase, w, cx| {
                if phase.bubble() && e.button == MouseButton::Left && area.is_hovered(w) {
                    let offset = e.position.y - top;
                    let grip = if offset >= px(0.) && offset <= len {
                        offset
                    } else {
                        click(e.position.y, len / 2., w);
                        len / 2.
                    };
                    grab.update(cx, |value, _| *value = Some(grip));
                    w.refresh();
                    w.prevent_default();
                    cx.stop_propagation();
                }
            });
            let moving = drag.clone();
            w.on_mouse_event(move |e: &MouseMoveEvent, phase, w, cx| {
                if !phase.bubble() {
                    return;
                }
                if let Some(offset) = *moving.read(cx) {
                    if e.dragging() {
                        scroll(e.position.y, offset, w);
                        cx.stop_propagation();
                    } else {
                        moving.update(cx, |value, _| *value = None);
                        w.refresh();
                    }
                } else if hovered != hit.is_hovered(w) {
                    w.refresh();
                }
            });
            w.on_mouse_event(move |e: &MouseUpEvent, phase, w, cx| {
                if phase.capture() && e.button == MouseButton::Left && drag.read(cx).is_some() {
                    drag.update(cx, |value, _| *value = None);
                    w.refresh();
                    cx.stop_propagation();
                }
            });
        },
    )
    .absolute()
    .inset_0()
}
