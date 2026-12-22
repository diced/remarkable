import { composeArtwork, pointsPerUnit } from '../src/render/artwork';
import type { Book } from './pages';
import { assembleNativeScene } from '../src/render/native';
import { nativeArtwork } from '../src/render/nativeInk';

// The browser's notebook text layout uses the worker font set and a tiny
// offscreen measurement surface. Accept only the reader's bundled font bytes.
class LocalFont {
  constructor(
    readonly name: string,
    readonly source: string,
  ) {}
  async load() {
    const prefix = 'url(data:font/woff2;base64,';
    if (!this.source.startsWith(prefix) || !this.source.endsWith(')')) throw Error();
    // Plain ink PDFs need neither the native image library nor fonts.
    const { Canvas, GlobalFonts } = await import('@napi-rs/canvas');
    const bytes = Buffer.from(this.source.slice(prefix.length, -1), 'base64');
    if (!GlobalFonts.register(bytes, this.name)) throw Error();
    Object.assign(globalThis, { OffscreenCanvas: Canvas });
    return this;
  }
}
Object.assign(globalThis, { self: { fonts: new Set<LocalFont>() }, FontFace: LocalFont });

type Size = { width: number; height: number };
export type PageArt = Awaited<ReturnType<typeof artwork>>;
export async function artwork(book: Book, index: number, source?: Size) {
  const page = book.sheets[index];
  const width = source ? source.width / pointsPerUnit : book.width;
  const height = source ? source.height / pointsPerUnit : book.height;
  const native = page.scene
    ? await assembleNativeScene(
        await nativeArtwork(book.data.get(page.scene)!, width, height, !!source, book.landscape),
        { loadImage: async (name) => book.image(page.id, name) ?? null },
      )
    : null;
  const art = await composeArtwork({
    native,
    width,
    height,
    source: !!source,
    template: page.template,
    patterns: book.patterns,
    signal: book.signal,
  });
  for (const warning of art.warnings) book.warnings.add(warning);
  return art;
}
