import { createCanvas, loadImage, type Canvas } from '@napi-rs/canvas';
import type { PDFDocumentProxy, PDFPageProxy } from 'pdfjs-dist/legacy/build/pdf.mjs';
import { paintCaptures, sceneArtwork } from './scene';
import { pointsPerUnit, type Book } from './pages';

type Size = { width: number; height: number };
export type PageArt = Awaited<ReturnType<typeof artwork>>;
export async function artwork(book: Book, index: number, source?: Size) {
  const page = book.sheets[index];
  const width = source ? source.width / pointsPerUnit : book.width;
  const height = source ? source.height / pointsPerUnit : book.height;
  const scene = page.scene ? await sceneArtwork(book.data.get(page.scene)!, width, height, !!source) : null;
  for (const warning of scene?.warnings ?? []) book.warnings.add(warning);
  const w = scene?.width ?? width,
    h = scene?.height ?? height;
  if (!(w > 0 && h > 0 && w <= 100_000 && h <= 100_000)) throw Error();
  let pattern = '';
  if (
    !source &&
    scene?.backgroundVisible !== false &&
    page.template &&
    page.template.toLowerCase() !== 'blank'
  ) {
    try {
      pattern = await book.patterns.render(page.template, w, h, book.signal);
    } catch {
      book.warnings.add('The page template could not be rendered.');
    }
  }
  return {
    scene,
    pattern,
    w,
    h,
    sourceX: (scene?.offsetX ?? 0) * pointsPerUnit,
    sourceY: (scene?.offsetY ?? 0) * pointsPerUnit,
    width: w * pointsPerUnit,
    height: h * pointsPerUnit,
    documentVisible: scene?.documentVisible ?? true,
  };
}

// Node's SVG renderer ignores CSS blend modes. Keep masks and transforms in
// both passes, then darken the actual page pixels beneath each marker.
const marker = 'style="mix-blend-mode:darken"';
const shapes =
  /<defs>[\s\S]*?<\/defs>|<style>[\s\S]*?<\/style>|<text\b[^>]*>[\s\S]*?<\/text>|<(?:path|rect|circle|polyline|polygon)\b[^>]*\/>/g;
type CachedPattern = { svg: string; image: Awaited<ReturnType<typeof loadImage>> };
export async function composite(
  book: Book,
  index: number,
  art: PageArt,
  targetWidth: number,
  source?: PDFPageProxy,
  overlayOnly = false,
  cache?: Partial<CachedPattern>,
) {
  const { scene, pattern, w, h } = art;
  const scale = Math.min(targetWidth / w, 8192 / h, Math.sqrt(8_000_000 / (w * h)));
  const width = Math.max(1, Math.round(w * scale));
  const height = Math.max(1, Math.min(Math.round(h * scale), Math.floor(8_000_000 / width)));
  const canvas = createCanvas(width, height);
  const ctx = canvas.getContext('2d');
  if (source && art.documentVisible) {
    const zoom = canvas.width / w;
    await source.render({
      canvas: canvas as unknown as HTMLCanvasElement,
      viewport: source.getViewport({ scale: zoom / pointsPerUnit }),
      transform: [1, 0, 0, 1, (art.sourceX * zoom) / pointsPerUnit, (art.sourceY * zoom) / pointsPerUnit],
    }).promise;
  } else if (!overlayOnly) {
    ctx.fillStyle = 'white';
    ctx.fillRect(0, 0, width, height);
  }
  // Only generated paths and escaped text are accepted. Never use a supplied filename as a URL.
  async function layer(content: string, patterns?: Partial<CachedPattern>) {
    const svg =
      '<svg xmlns="http://www.w3.org/2000/svg" width="' +
      width +
      '" height="' +
      height +
      '" viewBox="0 0 ' +
      w +
      ' ' +
      h +
      '">' +
      content +
      '</svg>';
    const image =
      patterns?.svg === svg && patterns.image ? patterns.image : await loadImage(Buffer.from(svg));
    if (patterns) Object.assign(patterns, { svg, image });
    ctx.drawImage(image, 0, 0);
  }
  if (pattern) await layer(pattern, cache);
  if (scene) {
    await paintCaptures(ctx, scene, (name) => book.image(book.sheets[index].id, name), book.warnings);
    const drawing = scene.drawing;
    if (!drawing.includes(marker)) await layer(drawing);
    else {
      await layer(drawing.replace(shapes, (tag) => (tag.includes(marker) ? '' : tag)));
      ctx.globalCompositeOperation = 'darken';
      await layer(
        drawing.replace(shapes, (tag) => (tag.startsWith('<defs>') || tag.includes(marker) ? tag : '')),
      );
    }
  }
  return canvas;
}

async function jpeg(canvas: Canvas, maxBytes: number) {
  for (;;) {
    for (const quality of [85, 65, 45]) {
      const encoded = await canvas.encode('jpeg', quality);
      if (encoded.length <= maxBytes) return encoded.toString('base64');
    }
    if (canvas.width <= 128 && canvas.height <= 128) throw Error();
    const small = createCanvas(
      Math.max(1, Math.floor(canvas.width * 0.75)),
      Math.max(1, Math.floor(canvas.height * 0.75)),
    );
    small.getContext('2d').drawImage(canvas, 0, 0, small.width, small.height);
    canvas = small;
  }
}

export async function renderPages(book: Book, width: number, pdf?: PDFDocumentProxy) {
  const patterns: Partial<CachedPattern> = {};
  const maxBytes = Math.min(1 << 20, Math.floor((16 << 20) / book.pages.length));
  const results = new Map<number, Promise<string>>();
  async function one(number: number) {
    const index = number - 1;
    const sheet = book.sheets[index];
    const source = sheet.sourcePage === null ? undefined : await pdf!.getPage(sheet.sourcePage + 1);
    try {
      const art = await artwork(book, index, source?.getViewport({ scale: 1 }));
      const canvas = await composite(book, index, art, width, source, false, patterns);
      return jpeg(canvas, maxBytes);
    } finally {
      source?.cleanup();
    }
  }
  const images: string[] = [];
  // Keep at most two surfaces in flight to overlap encoding with page rendering.
  for (let i = 0; i < book.pages.length; i += 2) {
    const pair = book.pages.slice(i, i + 2).map((number) => {
      const saved = results.get(number);
      if (saved) return saved;
      const result = one(number);
      results.set(number, result);
      return result;
    });
    images.push(...(await Promise.all(pair)));
  }
  return { count: book.sheets.length, images, warnings: [...book.warnings] };
}
