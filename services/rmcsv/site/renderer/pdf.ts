import { PDFDocument } from 'pdf-lib';
import { openSource, pdfBytes, sourceDimensions } from '../src/export/documentExport';
import type { ArtworkElement } from '../src/export/vectorPage';
import { rasterType } from '../src/render/native';
import { openBook, type RenderRequest } from './pages';
import type { PageArt } from './paint';

// Only the reader's generated shape vocabulary reaches this adapter. Node
// has no DOMParser. Reject text, entities and unfamiliar markup so that the
// shared PDF exporter can fall back to a transparent, composited overlay.
class Shape implements ArtworkElement {
  readonly children: Shape[] = [];
  readonly attrs = new Map<string, string>();
  constructor(readonly localName: string) {}
  get firstElementChild() {
    return this.children[0] ?? null;
  }
  get childElementCount() {
    return this.children.length;
  }
  getAttribute(key: string) {
    return this.attrs.get(key) ?? null;
  }
  getAttributeNames() {
    return Array.from(this.attrs.keys());
  }
}

function shapes(svg: string): ArtworkElement | null {
  if (!svg || /<(?:mask|style|text)\b/.test(svg)) return null;
  const document = new Shape('root');
  const stack = [document];
  const tag = /<(\/?)([a-zA-Z]+)([^<>]*)>/y;
  const attr = /\s+([a-zA-Z-]+)="([^"&<>]*)"/y;
  let count = 0;
  while (tag.lastIndex < svg.length) {
    const match = tag.exec(svg);
    if (!match || stack.length > 82) return null;
    const [, closing, name, body] = match;
    if (closing) {
      if (body || stack.length <= 1 || stack.pop()!.localName !== name) return null;
      continue;
    }
    if (++count > 16_000) return null;
    const node = new Shape(name);
    const empty = body.endsWith('/');
    const end = body.length - Number(empty);
    attr.lastIndex = 0;
    while (attr.lastIndex < end) {
      const pair = attr.exec(body);
      if (!pair || node.attrs.has(pair[1])) return null;
      node.attrs.set(pair[1], pair[2]);
    }
    stack.at(-1)!.children.push(node);
    if (!empty) stack.push(node);
  }
  return stack.length === 1 && document.children.length === 1 ? document.firstElementChild : null;
}

const maxBytes = 64 << 20;

// A selective grant only has the chosen JPEGs. Embed them as supplied, in
// numbered order, without opening any source document or re-encoding images.
async function selectedImages({ id, data, pages }: RenderRequest) {
  if (pages.length || !data.size || data.size > 60) throw Error();
  const document = await PDFDocument.create();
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

export async function exportPDF(request: RenderRequest) {
  if (!request.data.has(request.id + '.content')) return selectedImages(request);
  const original = request.data.get(request.id + '.pdf');
  const source = original ? await openSource(original, new AbortController().signal) : undefined;
  try {
    const book = openBook(request, source?.input.getPageCount());
    if (!book.pages.length) throw Error();
    let cached: { index: number; art: PageArt } | undefined;
    async function getArt(index: number) {
      if (cached?.index === index) return cached.art;
      const { artwork } = await import('./paint');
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
        async renderArtwork(index) {
          const { scene, w, h, pattern, width, height, sourceX, sourceY, documentVisible } =
            await getArt(index);
          const svg = scene?.captures.length
            ? ''
            : '<svg viewBox="0 0 ' + w + ' ' + h + '">' + pattern + (scene?.drawing ?? '') + '</svg>';
          return { svg, width, height, sourceX, sourceY, documentVisible, warnings: [] };
        },
        async render(index, width, _signal, options) {
          const { composite } = await import('./paint');
          const art = await getArt(index);
          const canvas = await composite(book, index, art, width, undefined, options?.overlayOnly);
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
      { maxBytes, parseSVG: shapes },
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
