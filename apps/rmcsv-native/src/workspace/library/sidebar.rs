use super::*;

fn sidebar_action(
    id: &'static str,
    shape: &'static str,
    caption: &'static str,
    p: Palette,
) -> Stateful<Div> {
    focusable(row().id(id), p)
        .tab_index(1)
        .h(px(32.))
        .flex_shrink_0()
        .mx(px(6.))
        .px(px(9.))
        .gap(px(7.))
        .role(Role::Button)
        .aria_label(caption)
        .cursor_pointer()
        .rounded(px(5.))
        .hover(move |s| s.bg(rgb(p.hover)))
        .child(icon(shape, 16., p.accent))
        .child(caption)
}

impl Workspace {
    pub(super) fn folder_target(
        &self,
        row: Stateful<Div>,
        id: String,
        cx: &mut Cx,
    ) -> Stateful<Div> {
        let available = !self.library.in_trash() && self.session.read(cx).writable();
        let p = self.palette;
        row.when(available, |r| {
            r.drag_over::<ExternalPaths>(move |style, _, _, _| style.bg(rgb(p.selection)))
        })
        .on_drop(cx.listener(move |s, files: &ExternalPaths, _, cx| {
            if s.overlay.is_none() && s.reader.is_none() && !s.editing {
                s.upload_to(files.paths().to_vec(), id.clone(), cx);
            }
        }))
    }

    fn destination(
        &self,
        id: String,
        name: String,
        shape: &'static str,
        depth: Option<(usize, bool)>,
        cx: &mut Cx,
    ) -> Stateful<Div> {
        let p = self.palette;
        let active = self.library.location.id == id || (id == TRASH && self.library.in_trash());
        let folder = id.clone();
        let name = SharedString::from(name);
        let (level, expand) = depth.unwrap_or_default();
        let collapsed = expand && self.library.collapsed.contains(&folder);
        let left = if depth.is_some() {
            (4. + 12. * level.min(10) as f32).min(self.library.width - 110.)
        } else {
            10.
        };
        row()
            .id(SharedString::from(format!("nav-{id}")))
            .role(Role::Button)
            .aria_label(name.clone())
            .when(depth.is_some(), |s| {
                let title = name.clone();
                s.tooltip(move |_, cx| cx.new(|_| Tip(title.to_string(), p)).into())
            })
            .aria_selected(active)
            .when(expand, |s| s.aria_expanded(!collapsed))
            .w_full()
            .h(px(28.))
            .flex_shrink_0()
            .pl(px(left))
            .pr(px(if depth.is_some() { 10. } else { 3. }))
            .gap(px(6.))
            .rounded(px(5.))
            .cursor_pointer()
            .when(active, |x| {
                x.bg(rgb(p.selection)).font_weight(FontWeight::MEDIUM)
            })
            .when(!active, |x| x.hover(move |s| s.bg(rgb(p.hover))))
            .when(!id.starts_with(':'), |r| {
                self.folder_target(r, id.clone(), cx)
            })
            .on_click(cx.listener(move |s, _, w, cx| {
                w.focus(&s.focus, cx);
                s.visit(id.clone(), cx)
            }))
            .when(depth.is_some(), |s| {
                s.child(row().id("expand").w(px(12.)).h_full().when(expand, |s| {
                    s.role(Role::Button)
                        .aria_label(if collapsed {
                            "Expand folder"
                        } else {
                            "Collapse folder"
                        })
                        .aria_expanded(!collapsed)
                        .child(icon(
                            if collapsed {
                                "ForwardArrow"
                            } else {
                                "ExpandArrow"
                            },
                            12.,
                            p.muted,
                        ))
                        .on_click(cx.listener(move |s, _, _, cx| {
                            cx.stop_propagation();
                            if !s.library.collapsed.insert(folder.clone()) {
                                s.library.collapsed.remove(&folder);
                            }
                            if let Some(lib) = s.session.read(cx).library() {
                                s.library.rebuild_tree(&lib.docs);
                            }
                            cx.notify();
                        }))
                }))
            })
            .child(icon(shape, 16., p.accent))
            .child(div().flex_1().truncate().child(name))
    }

    pub(super) fn sidebar(&self, cx: &mut Cx) -> Div {
        let p = self.palette;
        let v = &self.library;
        let mut items = column()
            .id("places")
            .role(Role::Navigation)
            .aria_label("Library locations")
            .flex_1()
            .min_h_0()
            .gap(px(1.))
            .px(px(6.))
            .pt(px(7.));
        for (i, (id, caption, image)) in PLACES.into_iter().enumerate() {
            let modifier = if cfg!(windows) { "Ctrl+" } else { "⌘" };
            items = items.child(
                self.destination(id.into(), caption.into(), image, None, cx)
                    .tooltip(move |_, cx| {
                        cx.new(|_| Tip(format!("{caption}  {modifier}{}", i + 1), p))
                            .into()
                    }),
            );
        }
        if !v.tree.is_empty() {
            let folders = uniform_list(
                "folders",
                v.tree.len(),
                cx.processor(|s, range: std::ops::Range<usize>, _, cx| {
                    range
                        .map(|index| {
                            let (i, level, branch) = s.library.tree[index];
                            let doc = &s.library.docs[i];
                            s.destination(
                                doc.id.clone(),
                                doc.title.clone(),
                                "Folder",
                                Some((level, branch)),
                                cx,
                            )
                        })
                        .collect()
                }),
            );
            items = items.child(div().h(px(10.)).flex_shrink_0()).child(
                scroll_list("folder-scroll", folders, &v.sidebar_scroll, p)
                    .flex_1()
                    .min_h_0()
                    .w_full(),
            );
        }
        column()
            // Empty sidebar space and the virtual views are never destinations.
            .on_drop(|_: &ExternalPaths, _, _| {})
            .h_full()
            .relative()
            .w(px(v.width))
            .flex_shrink_0()
            .bg(rgb(p.panel))
            .border_r_1()
            .border_color(rgb(p.line))
            .child(items)
            .child(
                sidebar_action("clipboard", "Clipboard", "Clipboard", p)
                    .when_some(
                        self.session.read(cx).clipboard.state.as_ref(),
                        |r, state| {
                            let color = if state.paused { p.muted } else { p.accent };
                            r.aria_value(state.status.clone())
                                .when(state.connected, |r| {
                                    r.child(filler())
                                        .child(div().rounded_full().size(px(6.)).bg(rgb(color)))
                                })
                        },
                    )
                    .on_click(cx.listener(|s, _, w, cx| s.show_clipboard(w, cx))),
            )
            .child(
                sidebar_action("share", "ScreenShare", "Screen Share", p)
                    .mb(px(6.))
                    .on_click(|_, window, cx| window.dispatch_action(Box::new(crate::Share), cx)),
            )
            .child(
                div()
                    .absolute()
                    .right_0()
                    .top_0()
                    .h_full()
                    .w(px(4.))
                    .cursor(CursorStyle::ResizeLeftRight)
                    .on_mouse_down(
                        MouseButton::Left,
                        cx.listener(|s, _, _, cx| {
                            s.library.resizing = true;
                            cx.notify();
                            cx.stop_propagation()
                        }),
                    ),
            )
    }

    // Only register window-wide pointer handlers during a sidebar drag.
    pub(in crate::workspace) fn sidebar_drag(
        &self,
        root: Stateful<Div>,
        cx: &mut Cx,
    ) -> Stateful<Div> {
        if !self.library.resizing {
            return root;
        }
        root.cursor(CursorStyle::ResizeLeftRight)
            .on_mouse_move(cx.listener(|s, e: &MouseMoveEvent, _, cx| {
                if !e.dragging() {
                    s.finish_sidebar_drag(cx);
                    return;
                }
                let width = f32::from(e.position.x)
                    .round()
                    .clamp(LibraryView::MIN_WIDTH, LibraryView::MAX_WIDTH);
                if s.library.resizing && s.library.width != width {
                    s.library.width = width;
                    cx.notify();
                }
            }))
            .on_mouse_up(
                MouseButton::Left,
                cx.listener(|s, _, _, cx| s.finish_sidebar_drag(cx)),
            )
            .on_mouse_up_out(
                MouseButton::Left,
                cx.listener(|s, _, _, cx| s.finish_sidebar_drag(cx)),
            )
    }

    fn finish_sidebar_drag(&mut self, cx: &mut Cx) {
        if !std::mem::take(&mut self.library.resizing) {
            return;
        }
        self.session.update(cx, |st, cx| {
            if st.prefs.sidebar_width != self.library.width {
                st.prefs.sidebar_width = self.library.width;
                st.save_settings(cx);
            }
        });
        cx.notify();
    }
}
