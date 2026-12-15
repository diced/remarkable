//! Raster jobs share a bounded queue across the reader, export and PDF tools.
use super::*;

impl Workspace {
    pub(super) fn request_preview(&mut self, doc: Arc<Book>, key: Key, cx: &mut Cx) {
        let cache = &mut self.previews;
        if cache.hidden || cache.keep_pending(key) {
            return;
        }
        let small = key.2.is_thumbnail();
        let limit = if small { 2 } else { 3 };
        let weak = Arc::downgrade(&doc);
        if cache.busy.len() < limit {
            self.start_preview(weak, key, cx);
        } else if small || cache.grid_slots > 0 {
            // A thumbnail in the reader can reuse a free slot without
            // making the entire window lay out the rail again first.
            cache.waiting.push_back((key, weak));
        }
    }

    fn start_preview(&mut self, weak: Weak<Book>, key: Key, cx: &mut Cx) {
        let (_, index, raster) = key;
        let cache = &mut self.previews;
        let stop = CancellationToken::new();
        cache.busy.insert(
            key,
            Pending {
                stop: stop.clone(),
                seen: cache.stamp,
            },
        );
        let queued = weak.clone();
        let vectors = cache.vectors.clone();
        let render = self.session.read(cx).runtime.spawn_blocking(move || {
            // A queued job must not keep a closed book or its original PDF alive.
            let doc = queued.upgrade().context("Document closed.")?;
            let (width, clip) = match raster {
                Raster::Whole(width) => (width, None),
                Raster::Detail(Region {
                    full: [width, height],
                    rect: [x, y, w, h],
                }) => (width, Some([height, x, y, w, h])),
            };
            let check = || {
                anyhow::ensure!(!stop.is_cancelled(), "Preview cancelled.");
                Ok(())
            };
            let (mut image, warning) = vectors.render_checked(&doc, index, width, clip, check)?;
            let size = image.as_raw().len();
            for block in image.as_mut().chunks_mut(1 << 20) {
                check()?;
                for pixel in block.as_chunks_mut::<4>().0 {
                    pixel.swap(0, 2);
                }
            }
            Ok::<_, anyhow::Error>((
                Arc::new(RenderImage::new([image::Frame::new(image)])),
                size,
                warning,
            ))
        });
        cx.spawn(async move |this, cx| {
            let result = render
                .await
                .context("Page rendering stopped")
                .and_then(|v| v);
            let _ = this.update(cx, |s, cx| {
                let cache = &mut s.previews;
                let Some(job) = cache.busy.remove(&key) else {
                    return;
                };
                if cache.hidden {
                    return;
                }
                if job.stop.is_cancelled() || weak.strong_count() == 0 {
                    // A visible grid may have been waiting for a render slot.
                    if s.reader.is_some() || s.editing {
                        cx.notify();
                    }
                    return;
                }
                let (image, size, warning) = match result {
                    Ok((frame, n, warning)) => (Ok(frame), n, warning),
                    Err(err) => (Err(err.to_string()), 0, None),
                };
                cache.insert(
                    key,
                    Cached {
                        document: weak,
                        image,
                        warning,
                        size,
                        seen: cache.stamp,
                    },
                    cx,
                );
                if cache.grid_slots == 0 && !raster.is_thumbnail() {
                    // Show a readable page as soon as it arrives. A rail of
                    // pending thumbnails shouldn't delay the main image.
                    cache.repaint = None;
                    cx.notify();
                } else {
                    s.next_tile(cx);
                }
            });
        })
        .detach();
    }

    // Keep the same number of workers busy between frames. A duplicate
    // sheet in a draft can refer to a page already rendered or in flight.
    fn next_tile(&mut self, cx: &mut Cx) {
        let cache = &mut self.previews;
        while let Some((key, weak)) = cache.waiting.pop_front() {
            if weak.strong_count() == 0
                || cache.busy.contains_key(&key)
                || cache.frames.contains_key(&key)
            {
                continue;
            }
            // Request the next frame once for the burst. The final completions
            // and main reader pages still paint immediately.
            cache.repaint.get_or_insert_with(|| {
                cx.spawn(async |owner, cx| {
                    cx.background_executor()
                        .timer(Duration::from_millis(16))
                        .await;
                    let _ = owner.update(cx, |_, cx| cx.notify());
                })
            });
            self.start_preview(weak, key, cx);
            return;
        }
        cache.repaint = None;
        cx.notify();
    }
}
