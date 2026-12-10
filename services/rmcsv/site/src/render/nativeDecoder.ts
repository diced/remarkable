import type { NativeArtwork } from './nativeInk';

type DecodeOptions = { width?: number; height?: number; sourcePage?: boolean; signal?: AbortSignal };
const waiting = new Set<() => void>();
let running = 0;

async function acquire(signal?: AbortSignal) {
  signal?.throwIfAborted();
  while (running >= 2) {
    if (waiting.size >= 16) throw Error('Too many pages are being rendered at once.');
    await new Promise<void>((resolve, reject) => {
      const wake = () => {
        waiting.delete(wake);
        signal?.removeEventListener('abort', cancel);
        resolve();
      };
      const cancel = () => {
        waiting.delete(wake);
        reject(signal?.reason);
      };
      waiting.add(wake);
      signal?.addEventListener('abort', cancel, { once: true });
    });
    signal?.throwIfAborted();
  }
  running++;
}

async function request(
  worker: Worker,
  bytes: Uint8Array<ArrayBuffer>,
  { width, height, sourcePage, signal }: DecodeOptions,
) {
  let abort: (() => void) | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    return await new Promise<NativeArtwork>((resolve, reject) => {
      abort = () => reject(signal?.reason);
      timer = setTimeout(() => reject(Error('The native page took too long to render.')), 12_000);
      worker.onmessage = (event: MessageEvent<{ art?: NativeArtwork; error?: string }>) => {
        if (event.data.art) resolve(event.data.art);
        else reject(Error(event.data.error));
      };
      worker.onerror = (event) => {
        event.preventDefault();
        reject(Error('The native page renderer could not start.'));
      };
      signal?.addEventListener('abort', abort, { once: true });
      // The caller hands over the verified scene buffer. The worker clears it after decoding.
      worker.postMessage({ bytes, width, height, sourcePage }, [bytes.buffer]);
    });
  } finally {
    clearTimeout(timer);
    if (abort) signal?.removeEventListener('abort', abort);
    worker.onmessage = null;
    worker.onerror = null;
  }
}

// A document can reuse one worker between adjacent pages. Aborted, timed out,
// and failed jobs discard their worker. Closing the document releases it immediately.
export function createSceneDecoder(lifetime: AbortSignal) {
  let idle: Worker | undefined;
  let idleTimer: ReturnType<typeof setTimeout> | undefined;
  function clearIdle() {
    clearTimeout(idleTimer);
    idle?.terminate();
    idle = undefined;
  }
  lifetime.addEventListener('abort', clearIdle, { once: true });

  return async (bytes: Uint8Array<ArrayBuffer>, options: DecodeOptions) => {
    const signal = options.signal ? AbortSignal.any([lifetime, options.signal]) : lifetime;
    await acquire(signal);
    let worker: Worker | undefined;
    try {
      signal.throwIfAborted();
      clearTimeout(idleTimer);
      worker = idle ?? new Worker(new URL('./native.worker.ts', import.meta.url), { type: 'module' });
      idle = undefined;
      const art = await request(worker, bytes, { ...options, signal });
      if (!idle && !signal.aborted) {
        idle = worker;
        worker = undefined;
        idleTimer = setTimeout(clearIdle, 3_000);
      }
      return art;
    } finally {
      worker?.terminate();
      running--;
      waiting.values().next().value?.();
    }
  };
}
