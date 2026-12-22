import { waitForSignal } from '../lib/waitForSignal';
import type { Page } from '../viewer/pages';
import type { NativeScene } from './native';

interface Pending<T> {
  result: Promise<T>;
  cancel: AbortController;
  readers: number;
}

// The rail, reader and exporter can request the same work concurrently.
// Each open document owns its caches, including during a revision change.
abstract class RenderCache<K, T> {
  private readonly ready = new Map<K, { value: T; size: number }>();
  private readonly pending = new Map<K, Pending<T>>();
  private bytes = 0;
  private readonly lifetime: AbortSignal;

  protected abstract readonly maxEntries: number;
  protected abstract readonly maxBytes: number;
  protected abstract measure(page: K, value: T): number;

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

  async get(page: K, signal: AbortSignal, load: (signal: AbortSignal) => Promise<T>) {
    signal.throwIfAborted();
    this.lifetime.throwIfAborted();
    const cached = this.ready.get(page);
    if (cached) {
      this.ready.delete(page);
      this.ready.set(page, cached);
      return cached.value;
    }

    let job = this.pending.get(page);
    if (!job) {
      const cancel = new AbortController();
      const work = AbortSignal.any([this.lifetime, cancel.signal]);
      const result = load(work).then((value) => {
        work.throwIfAborted();
        this.remember(page, value);
        return value;
      });
      job = { cancel, result, readers: 0 };
      this.pending.set(page, job);
    }
    job.readers++;
    try {
      // The browser can finish a canvas encode after its document closes.
      // Release its readers immediately, including callers with their own signal.
      const request = AbortSignal.any([this.lifetime, signal]);
      const value = await waitForSignal(job.result, request);
      request.throwIfAborted();
      return value;
    } finally {
      if (--job.readers === 0 && this.pending.get(page) === job) {
        this.pending.delete(page);
        job.cancel.abort();
      }
    }
  }

  has(page: K) {
    return this.ready.has(page) || this.pending.has(page);
  }

  private remember(page: K, value: T) {
    const size = this.measure(page, value);
    if (!size || size > this.maxBytes) return;
    this.ready.set(page, { value, size });
    this.bytes += size;
    while (this.ready.size > this.maxEntries || this.bytes > this.maxBytes) {
      const oldest = this.ready.entries().next().value!;
      this.bytes -= oldest[1].size;
      this.ready.delete(oldest[0]);
    }
  }
}

export class SceneCache extends RenderCache<Page, NativeScene> {
  protected readonly maxEntries = 8;
  protected readonly maxBytes = 24 << 20;
  // Keep the answer for the life of this page even when its artwork is evicted.
  private readonly marked = new WeakMap<Page, boolean>();

  hasMarks(page: Page) {
    return this.marked.get(page);
  }

  protected measure(page: Page, scene: NativeScene) {
    this.marked.set(page, scene.hasMarks);
    // Allow for UTF-16 even when the engine stores ASCII compactly.
    const size = (scene.svg.length + (scene.typed?.length ?? 0)) * 2;
    return scene.retryable || size > 16 << 20 ? 0 : size;
  }
}

interface Thumbnail {
  blob: Blob;
  fallback?: boolean;
}

export class ThumbnailCache extends RenderCache<string, Thumbnail> {
  protected readonly maxEntries = 128;
  protected readonly maxBytes: number;

  constructor(lifetime: AbortSignal, retain = true) {
    super(lifetime);
    this.maxBytes = retain ? 2 << 20 : 0;
  }

  protected measure(_key: string, { blob, fallback }: Thumbnail) {
    // A failed full render should retry on the next visit.
    return fallback ? 0 : blob.size;
  }
}
