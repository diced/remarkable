use super::*;
use crate::protocol::{LocalData, ServerUsage, SnapshotUsage, StorageUsage};

fn size(bytes: u64) -> String {
    let mut value = bytes as f64;
    let mut unit = "B";
    for next in ["KiB", "MiB", "GiB", "TiB"] {
        if value < 1024. {
            break;
        }
        value /= 1024.;
        unit = next;
    }
    if value >= 100. || value.fract() == 0. {
        format!("{value:.0} {unit}")
    } else {
        format!("{value:.1} {unit}")
    }
}

const ACTION_WIDTH: f32 = 92.;

fn heading(title: &'static str, subtitle: impl Into<SharedString>, bytes: u64, p: Palette) -> Div {
    row()
        .gap(px(9.))
        .child(div().font_weight(FontWeight::SEMIBOLD).child(title))
        .child(label(subtitle, p))
        .child(filler())
        .child(
            div()
                .text_size(px(15.))
                .font_weight(FontWeight::SEMIBOLD)
                .child(size(bytes)),
        )
}

fn swatch(color: u32) -> Div {
    div()
        .size(px(8.))
        .flex_shrink_0()
        .rounded_full()
        .bg(rgb(color))
}

// Snapshot bars show composition. Limited stores use the configured capacity.
fn bar(total: u64, segments: &[(u64, u32)], p: Palette) -> Div {
    let mut track = row()
        .w_full()
        .h(px(8.))
        .rounded_full()
        .overflow_hidden()
        .flex_shrink_0()
        .bg(rgb(p.line));
    let mut remaining = total;
    for &(bytes, color) in segments {
        let bytes = bytes.min(remaining);
        if bytes == 0 {
            continue;
        }
        let fraction = bytes as f64 / total as f64;
        track = track.child(
            div()
                .h_full()
                .w(relative(fraction as f32))
                .bg(rgb(color))
                .when(remaining == total, |d| d.rounded_l_full())
                .when(remaining == bytes, |d| d.rounded_r_full()),
        );
        remaining -= bytes;
    }
    track
}

pub(super) fn index_progress(current: usize, total: usize, p: Palette) -> Stateful<Div> {
    // The progress event names the document that just started.
    let done = current.saturating_sub(1);
    bar(total as u64, &[(done as u64, p.secondary_accent)], p)
        .mt(px(3.))
        .h(px(4.))
        .id("index-progress")
        .role(Role::ProgressIndicator)
        .aria_label("Handwriting indexing")
        .aria_min_numeric_value(0.)
        .aria_max_numeric_value(total as f64)
        .aria_numeric_value(done as f64)
}

fn snapshot(usage: SnapshotUsage, p: Palette) -> Div {
    let segments = [
        (usage.notebooks, p.accent),
        (usage.pdfs, p.secondary_accent),
        (usage.other, p.line),
    ];
    let mut legend = row().justify_between();
    for (name, (bytes, color)) in ["Notebooks", "PDFs", "Other"].into_iter().zip(segments) {
        legend = legend.child(
            row()
                .gap(px(6.))
                .child(swatch(color))
                .child(name)
                .child(label(size(bytes), p)),
        );
    }
    let detail = "Includes Trash. Older versions and pending uploads are excluded.";
    column()
        .gap(px(8.))
        .child(
            heading("Latest snapshot", "Includes Trash", usage.total, p)
                .id("server-usage")
                .aria_description(detail)
                .tooltip(move |_, cx| cx.new(|_| Tip(detail.into(), p)).into()),
        )
        .child(bar(usage.total, &segments, p))
        .child(legend)
}

fn category(name: &'static str, color: u32, bytes: u64, detail: Div) -> Div {
    row()
        .gap(px(14.))
        .min_h(px(42.))
        .child(
            column()
                .flex_1()
                .gap(px(1.))
                .child(row().gap(px(7.)).child(swatch(color)).child(name))
                .child(detail.ml(px(15.))),
        )
        .child(div().font_weight(FontWeight::MEDIUM).child(size(bytes)))
}

fn cache_detail(info: StorageUsage, state: &Session, p: Palette) -> Div {
    if state.indexing.running() {
        return label("Stop indexing to remove offline files.", p);
    }
    if state.offline.downloading().is_some() {
        return label("Downloading…", p);
    }
    let used = info.cached_bytes;
    let limit = info.cache_limit;
    let percent = 100. * used as f64 / limit.max(1) as f64;
    let amount = if used > 0 && percent < 1. {
        "<1%".into()
    } else {
        format!("{percent:.0}%")
    };
    let meter = bar(limit, &[(used, p.accent)], p)
        .w(px(64.))
        .h(px(4.))
        .id("file-cache-meter")
        .role(Role::Meter)
        .aria_label("File cache usage")
        .aria_value(format!("{} of {}", size(used), size(limit)))
        .aria_min_numeric_value(0.)
        .aria_max_numeric_value(limit as f64)
        .aria_numeric_value(used as f64);
    row()
        .gap(px(7.))
        .child(meter)
        .child(label(format!("{amount} of {}", size(limit)), p))
}

impl Workspace {
    pub(super) fn storage_view(&self, cx: &Cx) -> Div {
        let storage = &self.session.read(cx).storage;
        let p = self.palette;
        let status = if storage.removing_shared {
            Some("Removing synced results…")
        } else if storage.clearing.is_some() {
            Some("Clearing local data…")
        } else if storage.reading {
            Some("Measuring storage…")
        } else {
            storage.error.or(storage.message)
        };
        let mut view = column().gap(px(16.)).flex_shrink_0();
        let Some(usage) = storage.usage else {
            return view.h(px(288.)).justify_center().items_center().child(
                label(status.unwrap_or("Refresh to measure storage."), p)
                    .when(storage.error.is_some(), |v| v.text_color(rgb(p.warning))),
            );
        };
        view = match usage.server {
            Some(info) => {
                let summary = match storage.remote {
                    Some(remote) => self.server_storage(remote, info, cx),
                    None => label(
                        if storage.measuring_server {
                            "Measuring server storage…"
                        } else {
                            "Server totals unavailable · Showing the saved snapshot"
                        },
                        p,
                    ),
                };
                view.child(summary).child(snapshot(info, p))
            }
            None => view.child(label("Server usage is available after the first sync.", p)),
        };
        view.child(divider(p))
            .child(self.local_storage(usage, status, cx))
    }

    fn server_storage(&self, usage: ServerUsage, snapshot: SnapshotUsage, cx: &Cx) -> Div {
        let p = self.palette;
        let state = self.session.read(cx);
        let changes = usage.pending;
        let pending_limit = usage.pending_limit;
        let pending_note = if usage.conflicts > 0 {
            format!("{} need attention", usage.conflicts)
        } else {
            format!("{} of {} slots", changes.count, pending_limit.count)
        };
        let ink = usage.handwriting;
        let versions = usage.revisions.count;
        let description = format!(
            "{} objects · {versions} {}",
            usage.objects.count,
            if versions == 1 {
                "revision"
            } else {
                "revisions"
            }
        );
        let same_revision = snapshot.revision == usage.revisions.count;
        let objects = usage.objects.bytes.saturating_add(usage.revisions.bytes);
        let retained = if same_revision {
            objects.saturating_sub(snapshot.total)
        } else {
            objects
        };
        let view = column()
            .gap(px(7.))
            .child(heading("Server", description, usage.total_bytes, p))
            .child(
                row()
                    .gap(px(8.))
                    .child(if same_revision {
                        "History and other objects"
                    } else {
                        "All objects and revisions"
                    })
                    .child(filler())
                    .child(size(retained)),
            )
            .child(
                row()
                    .gap(px(8.))
                    .child("Pending")
                    .child(
                        label(pending_note, p)
                            .when(usage.conflicts > 0, |v| v.text_color(rgb(p.warning))),
                    )
                    .child(filler())
                    .child(
                        bar(pending_limit.bytes, &[(changes.bytes, p.accent)], p)
                            .w(px(52.))
                            .h(px(4.)),
                    )
                    .child(label(
                        format!("{} / {}", size(changes.bytes), size(pending_limit.bytes)),
                        p,
                    )),
            );
        let detail = if ink.count == 0 {
            "No synced results".to_string()
        } else {
            format!(
                "{} {} · {} / {}",
                ink.count,
                if ink.count == 1 { "doc" } else { "docs" },
                size(ink.bytes),
                size(usage.handwriting_limit.bytes)
            )
        };
        let mut line = row()
            .gap(px(8.))
            .child("Synced handwriting")
            .child(label(detail, p).truncate())
            .child(filler());
        if ink.count > 0 {
            let button = button("clear-shared-ink", "Remove…", false, p)
                .w(px(ACTION_WIDTH))
                .aria_label("Remove synced handwriting");
            let enabled = state.can_clear_shared_ink();
            line = line.child(
                button
                    .when(!enabled, |b| b.opacity(0.45).cursor_default())
                    .when(enabled, |b| {
                        focusable(b, p)
                            .on_click(cx.listener(|s, _, w, cx| s.remove_shared_prompt(w, cx)))
                    }),
            );
        }
        view.child(line)
    }

    fn remove_shared_prompt(&self, w: &mut Window, cx: &mut Cx) {
        let generation = self.generation;
        let result=w.prompt(PromptLevel::Warning,"Remove synced handwriting?",
            Some("This turns off sync here and removes the server copy. Notebooks and local results stay intact. Other computers with sync enabled can upload their results again."),
            &[PromptButton::cancel("Cancel"),PromptButton::new("Remove from server")],cx);
        cx.spawn(async move |owner, cx| {
            if matches!(result.await, Ok(1)) {
                let _ = owner.update(cx, |s, cx| {
                    s.session.update(cx, |state, cx| {
                        if state.generation == generation {
                            state.clear_shared_ink(cx)
                        }
                    })
                });
            }
        })
        .detach();
    }

    fn local_storage(&self, info: StorageUsage, status: Option<&'static str>, cx: &Cx) -> Div {
        let p = self.palette;
        let state = self.session.read(cx);
        let mut local = column().gap(px(9.));
        if let Some(bytes) = info.database_bytes {
            let title = if cfg!(windows) {
                "On this PC"
            } else {
                "On this Mac"
            };
            let caption = status.unwrap_or("Library database");
            let files = category(
                "File cache",
                p.accent,
                info.cached_bytes,
                cache_detail(info, state, p),
            );
            local = local
                .child(heading(title, caption, bytes, p))
                .child(bar(
                    bytes,
                    &[
                        (info.cached_bytes, p.accent),
                        (info.index_bytes, p.secondary_accent),
                    ],
                    p,
                ))
                .child(files.child(self.clear_button(LocalData::OfflineFiles, cx)));
        } else {
            local = local.child(label(
                status.unwrap_or("Temporary session. Signing out or quitting clears this index."),
                p,
            ));
        }
        let detail = if let Some((current, total)) = state.indexing.progress() {
            column()
                .child(label(format!("Indexing document {current} of {total}"), p))
                .child(index_progress(current, total, p))
        } else {
            let count = info.index_records;
            let noun = if count == 1 { "document" } else { "documents" };
            label(format!("{count} {noun}"), p)
        };
        local = local.child(
            category(
                "Handwriting index",
                p.secondary_accent,
                info.index_bytes,
                detail,
            )
            .child(self.clear_button(LocalData::Handwriting, cx)),
        );
        if let Some(bytes) = info.database_bytes {
            let other = bytes
                .saturating_sub(info.cached_bytes)
                .saturating_sub(info.index_bytes);
            local = local.child(
                category(
                    "Database and reusable space",
                    p.line,
                    other,
                    label("Freed space stays available to rmcsv.", p),
                )
                .child(div().w(px(ACTION_WIDTH)).flex_shrink_0()),
            );
        }
        local
    }

    fn clear_button(&self, data: LocalData, cx: &Cx) -> Stateful<Div> {
        let p = self.palette;
        let state = self.session.read(cx);
        let (id, name, title, detail, action) = match data {
            LocalData::OfflineFiles => (
                "remove-offline",
                "Remove…",
                "Remove offline copies?",
                "You’ll need a connection to reopen these files. Your server files, file list and handwriting index will stay intact.",
                "Remove copies",
            ),
            LocalData::Handwriting => (
                "clear-index",
                "Clear…",
                "Clear the handwriting index?",
                "This stops indexing and removes saved results on this device. Search or indexing can restore synced results. Your notebooks won’t change.",
                "Clear index",
            ),
        };
        let mut button = button(id, name, false, p)
            .w(px(ACTION_WIDTH))
            .aria_label(action);
        let mut detail = detail.to_owned();
        if let LocalData::OfflineFiles = data
            && let Some(info) = state.storage.usage
        {
            let count = state
                .offline
                .file_count()
                .map(|n| {
                    if n == 1 {
                        "1 offline file · ".to_owned()
                    } else {
                        format!("{n} offline files · ")
                    }
                })
                .unwrap_or_default();
            let hint = format!("{count}{} removable", size(info.removable_bytes));
            detail = format!("{hint}. {detail}");
            button = button
                .aria_description(hint.clone())
                .tooltip(move |_, cx| cx.new(|_| Tip(hint.clone(), p)).into());
        }
        if !state.can_clear(data) {
            return button.opacity(0.45).cursor_default();
        }
        focusable(button, p).on_click(cx.listener(move |s, _, w, cx| {
            let generation = s.generation;
            let result = w.prompt(
                PromptLevel::Warning,
                title,
                Some(&detail),
                &[PromptButton::cancel("Cancel"), PromptButton::new(action)],
                cx,
            );
            cx.spawn(async move |owner, cx| {
                if matches!(result.await, Ok(1)) {
                    let _ = owner.update(cx, |s, cx| {
                        s.session.update(cx, |state, cx| {
                            if state.generation == generation {
                                state.clear_local(data, cx);
                            }
                        })
                    });
                }
            })
            .detach();
        }))
    }
}
