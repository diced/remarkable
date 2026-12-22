import { deflateSync } from 'node:zlib';
import { setImmediate } from 'node:timers/promises';
import { createExportPDF, openSource, pdfBytes, sourceDimensions } from '../src/export/documentExport';
import { rasterType } from '../src/render/native';
import { openBook, type RenderRequest } from './pages';
import type { PageArt } from './scene';

const maxBytes = 64 << 20;

// A selective grant only has the chosen JPEGs. Embed them as supplied, in
// numbered order, without opening any source document or re-encoding images.
async function selectedImages({ id, data, pages }: RenderRequest) {
  if (pages.length || !data.size || data.size > 60) throw Error();
  const document = await createExportPDF();
  for (let i = 1; i <= data.size; i++) {
    const bytes = data.get(id + '/' + i + '.jpg');
    if (!bytes || bytes.length > 1 << 20 || rasterType(bytes) !== 'image/jpeg') throw Error();
    const image = await document.embedJpg(bytes);
    const { width, height } = image.scale(0.5);
    document.addPage([width, height]).drawImage(image, { width, height });
  }
  const bytes = await document.save();
  if (bytes.length > maxBytes) throw Error();
  return {
    count: data.size,
    pdf: Buffer.from(bytes.buffer, bytes.byteOffset, bytes.byteLength),
    warnings: [],
  };
}

async function webp(url: string) {
  const { loadImage, createCanvas } = await import('@napi-rs/canvas');
  const image = await loadImage(Buffer.from(url.slice(url.indexOf(',') + 1), 'base64'));
  const canvas = createCanvas(image.width, image.height);
  canvas.getContext('2d').drawImage(image, 0, 0);
  return canvas.encode('png');
}

export async function exportPDF(request: RenderRequest) {
  if (!request.data.has(request.id + '.content')) return selectedImages(request);
  const book = openBook(request);
  const original = book.original;
  const source = original ? await openSource(original, book.signal) : undefined;
  try {
    book.validate(source?.input.getPageCount());
    if (!book.pages.length) throw Error();
    let cached: { index: number; art: PageArt } | undefined;
    async function getArt(index: number) {
      if (cached?.index === index) return cached.art;
      const { artwork } = await import('./scene');
      const page = book.sheets[index];
      const view =
        page.sourcePage === null ? undefined : sourceDimensions(source!.input.getPage(page.sourcePage));
      const art = await artwork(book, index, view);
      cached = { index, art };
      return art;
    }
    const result = await pdfBytes(
      {
        pages: book.sheets,
        renderArtwork: getArt,
        async render(index, width, _signal, options) {
          // Canvas uses native finalizers. A chain of already resolved
          // promises can otherwise keep all large surfaces until process exit.
          await setImmediate();
          const { composite } = await import('./paint');
          const art = await getArt(index);
          const pass = options?.inkPass;
          const canvas = await composite(
            book,
            pass ? { ...art, ink: pass.ink, ...(pass.includePaper ? {} : { pattern: '', typed: '' }) } : art,
            width,
            undefined,
            options?.overlayOnly,
            undefined,
            options?.layer,
            options?.omitMarkers,
          );
          return {
            canvas: canvas as unknown as HTMLCanvasElement,
            width: art.width,
            height: art.height,
            warnings: [],
          };
        },
      },
      book.pages,
      source,
      book.signal,
      (messages) => messages.forEach((message) => book.warnings.add(message)),
      () => {},
      { maxBytes, deflate: deflateSync, webp },
    );
    return {
      count: book.sheets.length,
      pdf: Buffer.from(result.buffer, result.byteOffset, result.byteLength),
      warnings: [...book.warnings],
    };
  } finally {
    source?.release();
  }
}
