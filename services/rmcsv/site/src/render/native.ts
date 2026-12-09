import type { NativeArtwork } from './nativeInk';

export interface NativeSceneOptions {
  signal?: AbortSignal;
  width?: number;
  height?: number;
  sourcePage?: boolean;
  loadImage?: (filename: string, signal?: AbortSignal) => Promise<Blob | null>;
}
export interface NativeScene {
  offsetX: number;
  offsetY: number;
  blob: Blob;
  width: number;
  height: number;
  hasMarks: boolean;
  warnings: string[];
  backgroundVisible: boolean;
  documentVisible: boolean;
}
const waiting = new Set<() => void>();
let running = 0;
async function decode(
  bytes: Uint8Array<ArrayBuffer>,
  { width, height, signal, sourcePage }: NativeSceneOptions,
) {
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
  let worker: Worker | undefined;
  try {
    worker = new Worker(new URL('./native.worker.ts', import.meta.url), { type: 'module' });
    const job = worker;
    return await new Promise<NativeArtwork>((resolve, reject) => {
      const timer = setTimeout(
        () => finish(() => reject(Error('The native page took too long to render.'))),
        12_000,
      );
      const abort = () => finish(() => reject(signal?.reason));
      function finish(done: () => void) {
        clearTimeout(timer);
        signal?.removeEventListener('abort', abort);
        done();
      }
      job.onmessage = (e: MessageEvent<{ art?: NativeArtwork; error?: string }>) =>
        finish(() => (e.data.art ? resolve(e.data.art) : reject(Error(e.data.error))));
      job.onerror = (e) => {
        e.preventDefault();
        finish(() => reject(Error('The native page renderer could not start.')));
      };
      signal?.addEventListener('abort', abort, { once: true });
      job.postMessage({ bytes, width, height, sourcePage });
    });
  } finally {
    worker?.terminate();
    running--;
    waiting.values().next().value?.();
  }
}

// Attachment bytes are untrusted. Check container dimensions before handing them
// to the browser's image decoder; never embed SVG, URLs, or HTML from a notebook.
function rasterType(bytes: Uint8Array): string {
  const d = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
  const ok = (w: number, h: number) => w > 0 && h > 0 && w <= 16384 && h <= 16384 && w * h <= 16_000_000;
  if (
    bytes.length >= 33 &&
    d.getUint32(0) === 0x89504e47 &&
    d.getUint32(4) === 0x0d0a1a0a &&
    d.getUint32(12) === 0x49484452 &&
    ok(d.getUint32(16), d.getUint32(20))
  )
    return 'image/png';
  if (bytes.length >= 30 && d.getUint32(0) === 0x52494646 && d.getUint32(8) === 0x57454250) {
    const tag = d.getUint32(12);
    if (tag === 0x56503858 && !(bytes[20] & 2)) {
      const u24 = (i: number) => bytes[i] + 256 * bytes[i + 1] + 65536 * bytes[i + 2];
      if (ok(1 + u24(24), 1 + u24(27))) return 'image/webp';
    }
    if (tag === 0x56503820 && ok(d.getUint16(26, true) & 0x3fff, d.getUint16(28, true) & 0x3fff))
      return 'image/webp';
    if (tag === 0x5650384c && bytes[20] === 0x2f) {
      const size = d.getUint32(21, true);
      if (ok(1 + (size & 0x3fff), 1 + ((size >>> 14) & 0x3fff))) return 'image/webp';
    }
  }
  if (bytes.length >= 12 && d.getUint16(0) === 0xffd8) {
    for (let i = 2; i + 9 <= bytes.length && bytes[i] === 255;) {
      const m = bytes[i + 1];
      if (m === 255) {
        i++;
        continue;
      }
      if (m === 0xda || m === 0xd9) break;
      const n = d.getUint16(i + 2);
      if (n < 2 || i + 2 + n > bytes.length) break;
      if (
        [0xc0, 0xc1, 0xc2, 0xc3, 0xc5, 0xc6, 0xc7, 0xc9, 0xca, 0xcb, 0xcd, 0xce, 0xcf].includes(m) &&
        ok(d.getUint16(i + 7), d.getUint16(i + 5))
      )
        return 'image/jpeg';
      i += 2 + n;
    }
  }
  throw Error('Unsupported capture attachment.');
}
function base64(bytes: Uint8Array) {
  const chunks: string[] = [];
  for (let i = 0; i < bytes.length; i += 24_576)
    chunks.push(btoa(String.fromCharCode(...bytes.subarray(i, i + 24_576))));
  return chunks.join('');
}
export async function renderNativeScene(
  bytes: Uint8Array<ArrayBuffer>,
  options: NativeSceneOptions = {},
): Promise<NativeScene> {
  if (bytes.length > 8 * 1024 * 1024) throw Error('The native page exceeds the rendering limit.');
  const { drawing, images, ...scene } = await decode(bytes, options);
  const defs: string[] = [];
  let total = 0;
  for (const [i, name] of images.entries()) {
    options.signal?.throwIfAborted();
    try {
      const asset = await options.loadImage?.(name, options.signal);
      if (!asset || asset.size > 8 * 1024 * 1024 || total + asset.size > 16 * 1024 * 1024) throw Error();
      total += asset.size;
      const data = new Uint8Array(await asset.arrayBuffer());
      defs.push(
        `<image id="asset-${i}" width="1" height="1" preserveAspectRatio="none" href="data:${rasterType(data)};base64,${base64(data)}"/>`,
      );
    } catch {
      options.signal?.throwIfAborted();
      if (!scene.warnings.includes('A captured image is unavailable.'))
        scene.warnings.push('A captured image is unavailable.');
    }
  }
  options.signal?.throwIfAborted();
  const blob = new Blob(
    [
      `<svg xmlns="http://www.w3.org/2000/svg" width="${scene.width}" height="${scene.height}" viewBox="0 0 ${scene.width} ${scene.height}"><defs>`,
      ...defs,
      '</defs>',
      drawing,
      '</svg>',
    ],
    { type: 'image/svg+xml' },
  );
  return { ...scene, blob };
}
