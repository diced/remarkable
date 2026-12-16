import { waitForSignal } from '../lib/waitForSignal';
import type { Page } from '../viewer/pages';
import type { NativeScene } from './native';

interface PendingScene {
  result: Promise<NativeScene>;
  cancel: AbortController;
  readers: number;
}

// Thumbnails, the reader and the exporter may ask for the same scene at once.
export class SceneCache {
  // Keep the answer for the life of this page even when its artwork is evicted.
  private readonly marked = new WeakMap<Page, boolean>();
  private readonly ready = new Map<Page, NativeScene>();
  private readonly pending = new Map<Page, PendingScene>();
  private bytes = 0;
  private readonly lifetime: AbortSignal;

  constructor(lifetime: AbortSignal) {
    this.lifetime = lifetime;
    lifetime.addEventListener(
      'abort',
      () => {
        this.ready.clear();
        this.pending.clear();
        this.bytes = 0;
      },
      { once: true },
    );
  }

  async get(page: Page, signal: AbortSignal, load: (signal: AbortSignal) => Promise<NativeScene>) {
    signal.throwIfAborted();
    this.lifetime.throwIfAborted();
    const cached = this.ready.get(page);
    if (cached) {
      this.ready.delete(page);
      this.ready.set(page, cached);
      return cached;
    }

    let job = this.pending.get(page);
    if (!job) {
      const cancel = new AbortController();
      const work = AbortSignal.any([this.lifetime, cancel.signal]);
      const result = load(work).then((scene) => {
        work.throwIfAborted();
        this.remember(page, scene);
        return scene;
      });
      job = { cancel, result, readers: 0 };
      this.pending.set(page, job);
    }
    job.readers++;
    try {
      return await waitForSignal(job.result, signal);
    } finally {
      if (--job.readers === 0 && this.pending.get(page) === job) {
        this.pending.delete(page);
        job.cancel.abort();
      }
    }
  }

  hasMarks(page: Page) {
    return this.marked.get(page);
  }

  private remember(page: Page, scene: NativeScene) {
    this.marked.set(page, scene.hasMarks);
    if (scene.blob.size > 16 << 20) return;
    this.ready.set(page, scene);
    this.bytes += scene.blob.size;
    while (this.ready.size > 8 || this.bytes > 24 << 20) {
      const oldest = this.ready.entries().next().value!;
      this.bytes -= oldest[1].blob.size;
      this.ready.delete(oldest[0]);
    }
  }
}
