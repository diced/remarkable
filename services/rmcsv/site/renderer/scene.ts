import { Canvas, GlobalFonts, loadImage, type SKRSContext2D } from '@napi-rs/canvas';
import { rasterType } from '../src/render/native';
import { nativeArtwork, type NativeImage } from '../src/render/nativeInk';

// The browser's notebook text layout uses the worker font set and a tiny
// offscreen measurement surface. Accept only the reader's bundled font bytes.
class LocalFont {
  constructor(
    readonly name: string,
    readonly source: string,
  ) {}
  load() {
    return this;
  }
}
const loaded = new Set<string>();
const fonts = {
  add(face: LocalFont) {
    if (loaded.has(face.name)) return;
    const prefix = 'url(data:font/woff2;base64,';
    if (!face.source.startsWith(prefix) || !face.source.endsWith(')')) throw Error();
    const bytes = Buffer.from(face.source.slice(prefix.length, -1), 'base64');
    if (!GlobalFonts.register(bytes, face.name)) throw Error();
    loaded.add(face.name);
  },
};
Object.assign(globalThis, { self: { fonts }, FontFace: LocalFont, OffscreenCanvas: Canvas });

export async function sceneArtwork(bytes: Uint8Array, width: number, height: number, sourcePage: boolean) {
  const captures: NativeImage[] = [];
  const art = await nativeArtwork(bytes, width, height, sourcePage, (image) => captures.push(image));
  return { ...art, captures };
}

// The Node SVG decoder omits embedded images. Draw the validated attachments
// directly, clipped to the same native quadrilateral as the hosted reader.
export async function paintCaptures(
  ctx: SKRSContext2D,
  scene: Awaited<ReturnType<typeof sceneArtwork>>,
  find: (name: string) => Uint8Array | undefined,
  warnings: Set<string>,
) {
  if (!scene.captures.length) return;
  if (scene.drawing.includes('<mask ') || scene.captures.length > 64) {
    warnings.add('Some captured images could not be shown with the original masking.');
    return;
  }
  let total = 0;
  for (const capture of scene.captures) {
    ctx.save();
    try {
      const bytes = find(capture.name);
      if (!bytes || bytes.length > 8 << 20) throw Error();
      total += bytes.length;
      if (total > 16 << 20) throw Error();
      rasterType(bytes);
      const image = await loadImage(Buffer.from(bytes));
      ctx.scale(ctx.canvas.width / scene.width, ctx.canvas.height / scene.height);
      ctx.translate(capture.x + scene.offsetX, capture.y + scene.offsetY);
      ctx.beginPath();
      const [first, ...rest] = capture.vertices;
      ctx.moveTo(first.x, first.y);
      for (const p of rest) ctx.lineTo(p.x, p.y);
      ctx.closePath();
      ctx.clip();
      ctx.transform(...capture.matrix);
      ctx.drawImage(image, 0, 0, 1, 1);
    } catch {
      warnings.add('A captured image is unavailable.');
    } finally {
      ctx.restore();
    }
  }
  warnings.add('Captured images are shown beneath the ink.');
}
