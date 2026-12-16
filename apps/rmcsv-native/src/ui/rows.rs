use gpui::{prelude::*, *};

/// Up enters a list from below, Down enters from above.
pub fn list_target(
    key: &str,
    cursor: Option<usize>,
    count: usize,
    page_size: usize,
) -> Option<usize> {
    if matches!(key, "left" | "right") {
        return None;
    }
    let next = grid_target(key, cursor.unwrap_or_default(), count, 1, page_size)?;
    Some(match (cursor, key) {
        (None, "up" | "pageup") => count - 1,
        (None, "down" | "pagedown") => 0,
        _ => next,
    })
}

/// Follow a wheel scroll without changing columns. A sliver of the previous
/// row at the top of the viewport should not receive the next keystroke.
pub fn visible_grid_cursor(
    cursor: usize,
    count: usize,
    columns: usize,
    row_height: f32,
    top: f32,
    height: f32,
) -> usize {
    let first = (top / row_height - 0.5).ceil() as usize;
    let last = ((top + height) / row_height - 0.5).floor() as usize;
    let row = (cursor / columns).clamp(first, last.max(first));
    (row * columns + cursor % columns).min(count.saturating_sub(1))
}

pub fn grid_target(
    key: &str,
    cursor: usize,
    count: usize,
    columns: usize,
    visible_rows: usize,
) -> Option<usize> {
    let last = count.checked_sub(1)?;
    let step = columns * visible_rows.max(1);
    Some(match key {
        "home" => 0,
        "end" => last,
        "left" => cursor.saturating_sub(1),
        "right" => (cursor + 1).min(last),
        "up" => cursor.saturating_sub(columns),
        "down" => (cursor + columns).min(last),
        "pageup" => cursor.saturating_sub(step),
        "pagedown" => (cursor + step).min(last),
        _ => return None,
    })
}

/// GPUI measures a uniform list twice per frame. Only construct tiles
/// and request previews when a row is actually going to be painted.
pub fn preview_list<T: 'static, R: IntoElement>(
    id: &'static str,
    count: usize,
    height: f32,
    cx: &Context<T>,
    render: impl Fn(&mut T, usize, &mut Window, &mut Context<T>) -> R + Copy + 'static,
) -> UniformList {
    let owner = cx.entity();
    uniform_list(id, count, move |range, _, _| {
        range
            .map(|index| {
                let owner = owner.clone();
                canvas(
                    move |bounds, w, cx| {
                        let mut row = owner
                            .update(cx, |s, cx| render(s, index, w, cx))
                            .into_any_element();
                        row.prepaint_as_root(
                            bounds.origin,
                            bounds.size.map(AvailableSpace::Definite),
                            w,
                            cx,
                        );
                        row
                    },
                    |_, mut row, w, cx| row.paint(w, cx),
                )
                .w_full()
                .h(px(height))
            })
            .collect()
    })
}
