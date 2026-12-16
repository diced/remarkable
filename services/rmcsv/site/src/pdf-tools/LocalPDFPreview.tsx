import { useCallback, useLayoutEffect, useState } from 'react';
import { PageRenderQueue } from '../viewer/pageRenderQueue';
import type { LocalPDF } from './pdfToolsEngine';

type Image = { url: string; size: number; users: number; cached: boolean };
type Listener = (image: Image | null) => void;
type Load = { listeners: Set<Listener>; cancel: () => void };

// Split sheets and inserted note pages can refer to the same source thumbnail.
// Retain one encoded image and URL so a returning tile can display it immediately.
export class LocalPreviews {
  private queue = new PageRenderQueue();
  private jobs = new Map<string, Load>();
  private images = new Map<string, Image>();
  private bytes = 0;

  private evict(key: string, image: Image) {
    this.images.delete(key);
    this.bytes -= image.size;
    image.cached = false;
    if (!image.users) URL.revokeObjectURL(image.url);
  }

  forgetSource(source: string) {
    const prefix = source + '/';
    for (const [key, job] of this.jobs) {
      if (!key.startsWith(prefix)) continue;
      job.cancel();
      this.jobs.delete(key);
    }
    for (const [key, image] of this.images) if (key.startsWith(prefix)) this.evict(key, image);
  }

  clear() {
    for (const job of this.jobs.values()) job.cancel();
    this.jobs.clear();
    for (const [key, image] of this.images) this.evict(key, image);
  }

  watch(source: string, number: number, pdf: LocalPDF, ready: (url: string | null) => void) {
    const key = source + '/' + number;
    let shown: Image | null = null;
    const deliver: Listener = (image) => {
      shown = image;
      if (image) image.users++;
      ready(image?.url ?? null);
    };
    const cached = this.images.get(key);
    let job = this.jobs.get(key);
    if (cached) {
      this.images.delete(key);
      this.images.set(key, cached);
      deliver(cached);
    } else {
      if (!job) {
        const listeners = new Set<Listener>();
        const task = this.queue.request(0, async (signal) => {
          let image: Image | null = null;
          try {
            const blob = await pdf.thumbnail(number, signal);
            if (signal.aborted) return;
            image = { url: URL.createObjectURL(blob), size: blob.size, users: 0, cached: true };
            this.images.set(key, image);
            this.bytes += image.size;
          } catch {
            if (signal.aborted) return;
          }
          this.jobs.delete(key);
          for (const listener of listeners) listener(image);
          listeners.clear();
          while (this.images.size > 48 || this.bytes > 8 * 1024 * 1024) {
            const oldest = this.images.entries().next().value!;
            this.evict(...oldest);
          }
        });
        job = { listeners, cancel: task.cancel };
        this.jobs.set(key, job);
      }
      job.listeners.add(deliver);
    }
    return () => {
      if (shown && --shown.users === 0 && !shown.cached) URL.revokeObjectURL(shown.url);
      if (job?.listeners.delete(deliver) && !job.listeners.size) {
        // Allow a replacement tile from the same React commit to take over.
        queueMicrotask(() => {
          if (this.jobs.get(key) === job && !job.listeners.size) {
            this.jobs.delete(key);
            job.cancel();
          }
        });
      }
    };
  }
}

export default function LocalPDFPreview({
  pdf,
  source,
  number,
  queue,
  onAspect,
}: {
  pdf: LocalPDF;
  source: string;
  number: number;
  queue: LocalPreviews;
  onAspect: (aspect: number) => void;
}) {
  const measure = useCallback(
    (image: HTMLImageElement | null) => {
      if (image?.naturalWidth && image.naturalHeight) onAspect(image.naturalWidth / image.naturalHeight);
    },
    [onAspect],
  );
  const [shown, setShown] = useState<{ source: string; number: number; url: string | null }>();
  useLayoutEffect(
    () => queue.watch(source, number, pdf, (url) => setShown({ source, number, url })),
    [source, pdf, number, queue],
  );
  const url = shown?.source === source && shown.number === number ? shown.url : undefined;
  return url ? (
    <img alt='' draggable={false} ref={measure} onLoad={(e) => measure(e.currentTarget)} src={url} />
  ) : (
    <span>{url === null ? 'Preview unavailable' : number}</span>
  );
}
