import { createCanvas, loadImage, type Canvas } from '@napi-rs/canvas';
import type { PDFDocumentProxy, PDFPageProxy } from 'pdfjs-dist/legacy/build/pdf.mjs';
import { artwork, type PageArt } from './scene';
import type { PaperLayer } from '../src/render/artwork';
import { drawInk } from './orderedInk';
import { pointsPerUnit, previewWarnings, type Book } from './pages';

type CachedPattern = { svg: string; image: Awaited<ReturnType<typeof loadImage>> };
export async function composite(
  book: Book,
  art: PageArt,
  targetWidth: number,
  source?: PDFPageProxy,
  overlayOnly = false,
  cache?: Partial<CachedPattern>,
  only?: PaperLayer,
  omitMarkers = false,
) {
  const { ink, pattern } = art;
  const w = art.width / pointsPerUnit,
    h = art.height / pointsPerUnit;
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
  if (pattern.includes('<text ') && (!only || only === 'pattern')) {
    const { notebookFonts } = await import('../src/render/notebookText');
    await notebookFonts();
  }
  if (only) {
    if (art[only]) await layer(art[only]);
    return canvas;
  }
  if (pattern) await layer(pattern, cache);
  if (art.typed) await layer(art.typed);
  if (ink) {
    // Decode plain strokes directly. For masks without blends or captures,
    // SVG avoids repeated boolean operations on nested eraser paths.
    if (ink.includes('<mask ') && !ink.includes('mix-blend-mode:darken') && !ink.includes('<use ')) {
      await layer(ink);
    } else await drawInk(ctx, ink, w, h, book.warnings, omitMarkers);
  }
  return canvas;
}

async function jpeg(canvas: Canvas, maxBytes: number) {
  let reduced = false;
  let dense = false;
  for (;;) {
    // If even the lowest quality was far too large, try that first at
    // the next size. Always return the highest fitting quality.
    let low: Buffer | undefined = dense ? await canvas.encode('jpeg', 45) : undefined;
    if (!low || low.length <= maxBytes) {
      const high = await canvas.encode('jpeg', 85);
      if (high.length <= maxBytes) return { encoded: high, reduced };
      reduced = true;
      if (!low && high.length > 2 * maxBytes) low = await canvas.encode('jpeg', 45);
      if (!low || low.length <= maxBytes) {
        const medium = await canvas.encode('jpeg', 65);
        if (medium.length <= maxBytes) return { encoded: medium, reduced };
        low ??= await canvas.encode('jpeg', 45);
        if (low.length <= maxBytes) return { encoded: low, reduced };
      }
    }
    dense = low.length > 2 * maxBytes;
    if (canvas.width <= 128 && canvas.height <= 128) throw Error();
    const small = createCanvas(
      Math.max(1, Math.floor(canvas.width * 0.75)),
      Math.max(1, Math.floor(canvas.height * 0.75)),
    );
    small.getContext('2d').drawImage(canvas, 0, 0, small.width, small.height);
    canvas = small;
  }
}

export async function renderPages(
  book: Book,
  width: number,
  pdf?: PDFDocumentProxy,
  batchSize = book.pages.length,
) {
  const patterns: Partial<CachedPattern> = {};
  // The relay may send only the misses of a larger selection.
  const maxBytes = Math.min(1 << 20, Math.floor((16 << 20) / batchSize));
  const results = new Map<number, ReturnType<typeof one>>();
  async function one(number: number, warnings: Set<string>) {
    const page = { ...book, warnings };
    const index = number - 1;
    const sheet = book.sheets[index];
    const source = sheet.sourcePage === null ? undefined : await pdf!.getPage(sheet.sourcePage + 1);
    try {
      const art = await artwork(page, index, source?.getViewport({ scale: 1 }));
      const canvas = await composite(page, art, width, source, false, patterns);
      return jpeg(canvas, maxBytes).then((result) => ({ ...result, warnings }));
    } finally {
      source?.cleanup();
    }
  }
  const images: Buffer[] = [];
  const reduced: boolean[] = [];
  const byPage: string[][] = [];
  // Keep at most two surfaces in flight to overlap encoding with page rendering.
  for (let i = 0; i < book.pages.length; i += 2) {
    const pair = book.pages.slice(i, i + 2).map((number) => {
      const saved = results.get(number);
      if (saved) return saved;
      const warnings = new Set<string>();
      const result = pdf ? previewWarnings.run(warnings, one, number, warnings) : one(number, warnings);
      results.set(number, result);
      return result;
    });
    for (const result of await Promise.all(pair)) {
      images.push(result.encoded);
      reduced.push(result.reduced);
      byPage.push([...result.warnings]);
    }
  }
  // Index the shared warning table so even 48 identical warnings fit the pipe header.
  const warnings = [...new Set([...book.warnings, ...byPage.flat()])];
  const pageWarnings =
    warnings.length && !book.warnings.size
      ? byPage.map((row) => row.map((warning) => warnings.indexOf(warning)))
      : undefined;
  return { count: book.sheets.length, images, reduced, warnings, pageWarnings };
}
