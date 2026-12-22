import { base64 } from '../lib/base64';
import type { NativeArtwork } from './nativeInk';
import { createSceneDecoder } from './nativeDecoder';

export interface NativeSceneOptions {
  signal?: AbortSignal;
  width?: number;
  height?: number;
  sourcePage?: boolean;
  landscape?: boolean;
  loadImage?: (filename: string, signal?: AbortSignal) => Promise<Blob | Uint8Array | null>;
}
export interface NativeScene extends Omit<NativeArtwork, 'drawing' | 'images'> {
  svg: string;
}
// Attachment bytes are untrusted. Check container dimensions before handing them
// to the browser's image decoder; never embed SVG, URLs, or HTML from a notebook.
export function rasterType(bytes: Uint8Array): string {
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
export function createNativeRenderer(lifetime: AbortSignal) {
  const decode = createSceneDecoder(lifetime);
  return async (bytes: Uint8Array<ArrayBuffer>, options: NativeSceneOptions): Promise<NativeScene> => {
    if (bytes.length > 8 * 1024 * 1024) throw Error('The native page exceeds the rendering limit.');
    return assembleNativeScene(await decode(bytes, options), options);
  };
}

// Resolve captures once, preserving their positions in the stroke sequence.
export async function assembleNativeScene(
  { drawing, images, ...scene }: NativeArtwork,
  options: NativeSceneOptions,
): Promise<NativeScene> {
  const defs: string[] = [];
  let total = 0;
  for (const [i, name] of images.entries()) {
    options.signal?.throwIfAborted();
    try {
      const asset = await options.loadImage?.(name, options.signal);
      if (!asset) throw Error();
      const size = asset instanceof Uint8Array ? asset.byteLength : asset.size;
      if (size > 8 << 20 || total + size > 16 << 20) throw Error();
      total += size;
      const data = asset instanceof Uint8Array ? asset : new Uint8Array(await asset.arrayBuffer());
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
  const start =
    '<svg xmlns="http://www.w3.org/2000/svg" width="' +
    scene.width +
    '" height="' +
    scene.height +
    '" viewBox="0 0 ' +
    scene.width +
    ' ' +
    scene.height +
    '">';
  const svg = start + '<defs>' + defs.join('') + '</defs>' + drawing + '</svg>';
  if (scene.typed) scene.typed = start + scene.typed + '</svg>';
  return { ...scene, svg, retryable: scene.retryable || defs.length !== images.length };
}
