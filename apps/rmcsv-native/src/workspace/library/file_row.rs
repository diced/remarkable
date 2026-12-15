use super::*;
use chrono::{DateTime, Local};

pub(super) fn kind(doc: &Document) -> (&'static str, &'static str) {
    match doc.kind.as_str() {
        "folder" => ("Folder", "Folder"),
        "notebook" => ("Book", "Notebook"),
        "epub" => ("BookOpen", "EPUB"),
        _ => ("FileText", "PDF"),
    }
}
fn modified(stamp: Option<i64>, compact: bool, today: chrono::NaiveDate) -> String {
    let Some(date) = stamp
        .and_then(DateTime::from_timestamp_millis)
        .map(|d| d.with_timezone(&Local))
    else {
        return "—".into();
    };
    if date.date_naive() == today {
        date.format(if compact {
            "%-I:%M %p"
        } else {
            "Today, %-I:%M %p"
        })
        .to_string()
    } else {
        date.format("%b %-d, %Y").to_string()
    }
}

impl Workspace {
    fn show_actions(
        &mut self,
        index: usize,
        id: &str,
        position: Point<Pixels>,
        w: &mut Window,
        cx: &mut Cx,
    ) {
        // A refresh can move or remove a row between pointer down and pointer up.
        if self.library.row(index).is_none_or(|d| d.id != id) {
            return;
        }
        if !self.library.selected.contains(id) {
            self.choose(index, false, false, cx)
        }
        self.show_library_menu(Overlay::Context(position), false, w, cx);
    }

    pub(super) fn file_row(
        &self,
        index: usize,
        compact: bool,
        a11y: bool,
        today: chrono::NaiveDate,
        cx: &mut Cx,
    ) -> Stateful<Div> {
        let doc = &self.library.docs[self.library.rows[index]];
        let (shape, kind) = kind(doc);
        let p = self.palette;
        let active = self.library.selected.contains(&doc.id);
        let name = SharedString::from(doc.title.clone());
        let date = modified(doc.modified, compact, today);
        let offline = &self.session.read(cx).offline;
        let local = offline.contains(&doc.id);
        let downloading = offline.downloading() == Some(&doc.id);
        let show_folder = !doc.folder.is_empty() && self.library.can_reveal();
        let id = SharedString::from(doc.id.clone());
        let menu_id = id.clone();
        let click_id = id.clone();
        let tip = if show_folder {
            SharedString::from(path(doc))
        } else {
            name.clone()
        };
        let mut row = row()
            .id(id.clone())
            .role(Role::ListBoxOption)
            .aria_label(name.clone())
            .aria_selected(active)
            .aria_position_in_set(index + 1)
            .aria_size_of_set(self.library.rows.len())
            .when(a11y, |r| {
                let mut details = format!("{kind}, {date}");
                if show_folder {
                    details.push_str(", ");
                    details.push_str(&doc.folder);
                }
                if doc.pinned {
                    details.push_str(", Favorite");
                }
                if doc.pending {
                    details.push_str(", Pending");
                }
                if downloading {
                    details.push_str(", Downloading");
                } else if local {
                    details.push_str(", Available offline");
                }
                let owner = cx.weak_entity();
                let item = id.clone();
                r.aria_description(details)
                    .when(
                        self.overlay.is_none() && self.library.cursor == Some(index),
                        |r| r.aria_active_descendant(),
                    )
                    .on_a11y_action(AccessibleAction::Click, move |_, w, cx| {
                        let _ = owner.update(cx, |s, cx| {
                            if s.overlay.is_none()
                                && s.library.row(index).is_some_and(|d| d.id == item.as_ref())
                            {
                                s.choose(index, false, false, cx);
                                s.activate(false, false, w, cx);
                            }
                        });
                    })
            })
            .h(px(ROW_HEIGHT))
            .w_full()
            .pl(px(12.))
            .pr(px(8.))
            .gap(px(8.))
            .when(active, |s| s.bg(rgb(p.selection)))
            .when(!active, |s| s.hover(move |s| s.bg(rgb(p.hover))))
            .when(doc.kind == "folder", |row| {
                self.folder_target(row, doc.id.clone(), cx)
            })
            .on_mouse_down(
                MouseButton::Right,
                cx.listener(move |s, e: &MouseDownEvent, w, cx| {
                    s.show_actions(index, &menu_id, e.position, w, cx)
                }),
            )
            .on_click(cx.listener(move |s, e: &ClickEvent, w, cx| {
                cx.stop_propagation();
                if s.library
                    .row(index)
                    .is_none_or(|d| d.id != click_id.as_ref())
                {
                    return;
                }
                w.focus(&s.focus, cx);
                let m = e.modifiers();
                s.choose(index, m.secondary() && e.click_count() == 1, m.shift, cx);
                if e.click_count() == 2 && !m.shift {
                    s.activate(false, m.secondary(), w, cx)
                }
            }))
            .child(icon(
                shape,
                17.,
                if doc.kind == "folder" {
                    p.accent
                } else {
                    p.muted
                },
            ))
            .child(
                div()
                    .id("file-name")
                    .min_w_0()
                    .truncate()
                    .child(name)
                    .tooltip(move |_, cx| cx.new(|_| Tip(tip.to_string(), p)).into()),
            );
        if downloading {
            row = row.child(label("Downloading…", p));
        } else if local {
            row = row.child(offline_mark(p));
        }
        if doc.pinned {
            row = row.child(icon("Star", 13., p.accent));
        }
        if doc.pending {
            row = row.child(label("Pending", p));
        }
        if !compact && show_folder {
            row = row.child(
                label(doc.folder.replace('/', " / "), p)
                    .truncate()
                    .max_w(px(165.)),
            );
        }
        row.child(filler())
            .when(!compact, |r| {
                r.child(label(kind, p).w(px(84.)).flex_shrink_0())
            })
            .child(
                label(date, p)
                    .w(px(if compact { 84. } else { 122. }))
                    .flex_shrink_0(),
            )
            .child(
                glyph("options", "Ellipsis", "Options", p)
                    .when(a11y, |r| r.aria_label(format!("Options for {}", doc.title)))
                    .size(px(23.))
                    .on_click(cx.listener(move |s, e: &ClickEvent, w, cx| {
                        cx.stop_propagation();
                        s.show_actions(index, &id, e.position(), w, cx)
                    })),
            )
    }
}
