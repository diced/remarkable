import { AsyncLocalStorage } from 'node:async_hooks';
import { readFile } from 'node:fs/promises';
import { isRecord } from '../src/protocol/types';
import { DocumentTemplates } from '../src/render/templates';
import { documentPages } from '../src/viewer/pages';

export interface RenderRequest {
  binary?: boolean;
  id: string;
  pages: number[];
  batchSize?: number;
  data: Map<string, Uint8Array<ArrayBuffer>>;
  paths: string[];
  action: 'render' | 'text' | 'pdf' | 'inspect';
  width: number;
}
export { pointsPerUnit } from '../src/render/artwork';
const utf8 = new TextDecoder('utf-8', { fatal: true });

// PDF.js may request only standard fonts and character maps distributed with
// this package. Do not let a document supply a URL or a filesystem path.
class PDFAssets {
  async fetch({ kind, filename }: { kind: string; filename: string }) {
    const directory = kind === 'cMapUrl' ? 'cmaps' : kind === 'standardFontDataUrl' ? 'standard_fonts' : '';
    if (!directory || !/^[a-zA-Z0-9_-]+\.(bcmap|ttf|pfb)$/.test(filename)) throw Error();
    const file = new URL(directory + '/' + filename, import.meta.resolve('pdfjs-dist/package.json'));
    return new Uint8Array(await readFile(file));
  }
}

async function getPDF(bytes: Uint8Array<ArrayBuffer>, action: RenderRequest['action']) {
  const { getDocument } = await import('pdfjs-dist/legacy/build/pdf.mjs');
  const options = {
    data: bytes,
    BinaryDataFactory: PDFAssets,
    useSystemFonts: false,
    disableFontFace: true,
    useWorkerFetch: false,
    enableXfa: false,
    isEvalSupported: false,
    useWasm: false,
    // With WASM disabled, PDF.js still imports the bundled JS implementations
    // of JPEG 2000, JBIG2 and CCITT from this directory.
    wasmUrl: new URL('wasm/', import.meta.resolve('pdfjs-dist/package.json')).href,
    disableAutoFetch: true,
    disableStream: true,
    disableRange: true,
    isOffscreenCanvasSupported: false,
    isImageDecoderSupported: false,
    // Inspection may need annotation layer operators, never the image pixels.
    maxImageSize: action === 'inspect' ? 0 : 16_000_000,
    canvasMaxAreaInBytes: 64_000_000,
    verbosity: action === 'render' ? 1 : 0,
  };
  return getDocument(options);
}

function json(bytes: Uint8Array | undefined, limit: number) {
  if (!bytes || bytes.length > limit) throw Error();
  const value: unknown = JSON.parse(utf8.decode(bytes));
  if (!isRecord(value)) throw Error();
  return value;
}

function size(value: unknown, fallback: number) {
  return typeof value === 'number' && value > 0 && value <= 100_000 ? value : fallback;
}

export type Book = ReturnType<typeof openBook>;
// PDF.js reports warnings via console while two pages may be rendering.
// Route them to the same per-page set as the native scene warnings.
export const previewWarnings = new AsyncLocalStorage<Set<string>>();
export function openBook(request: RenderRequest) {
  const { id, data, paths } = request;
  const content = json(data.get(id + '.content'), 16 << 20);
  const templateBytes = data.get(id + '.pagedata');
  if (templateBytes && templateBytes.length > 2 << 20) throw Error();
  const templates = utf8.decode(templateBytes).split(/\r?\n/, 20_000);
  const sheets = documentPages(content, id, paths, 0, templates);
  const pages = request.pages.length ? request.pages : sheets.map((_, index) => index + 1);
  // Some notebooks insert blank writing sheets inside a PDF. Those sheets
  // remain useful even if the original is huge, absent, or can't be parsed.
  const needsOriginal = !sheets.length || pages.some((n) => sheets[n - 1]?.sourcePage !== null);
  const original = needsOriginal ? data.get(id + '.pdf') : undefined;
  function validate(pdfCount = 0) {
    if (!sheets.length && pdfCount) {
      // Legacy PDFs without a page list take their count from the original.
      sheets.push(...documentPages(content, id, paths, pdfCount, templates));
      if (!pages.length) for (let i = 1; i <= sheets.length; i++) pages.push(i);
    }
    for (const number of pages) {
      const sheet = sheets[number - 1];
      if (!sheet || (sheet.scene && !data.has(sheet.scene))) throw Error();
      const source = sheet.sourcePage;
      if (source !== null && (source < 0 || source >= pdfCount)) throw Error();
    }
  }
  const patterns = new DocumentTemplates(paths, async (path) => {
    // Custom templates may use measured textWidth expressions. Stock
    // templates already include fixed label measurements.
    const model = json(data.get(path), 1 << 20);
    const { notebookFonts } = await import('../src/render/notebookText');
    await notebookFonts();
    return model;
  });
  const orientation = content.orientation;
  const landscape = (isRecord(orientation) ? orientation.value : orientation) === 'landscape';
  const width = size(content.customZoomPageWidth, landscape ? 1872 : 1404);
  const height = size(content.customZoomPageHeight, landscape ? 1404 : 1872);
  const assets = new Map<string, string[]>();
  for (const path of paths) {
    if (!path.startsWith(id + '/') || !/\.(?:webp|png|jpe?g)$/i.test(path)) continue;
    const name = path.slice(path.lastIndexOf('/') + 1);
    const candidates = assets.get(name) ?? [];
    candidates.push(path);
    assets.set(name, candidates);
  }
  function image(page: string, name: string) {
    const matches = assets.get(name) ?? [];
    const local = matches.filter((path) => path.startsWith(id + '/' + page + '/'));
    const group = local.length ? local : matches;
    return group.length === 1 ? data.get(group[0]) : undefined;
  }
  return {
    content,
    original,
    validate,
    sheets,
    pages,
    data,
    landscape,
    width,
    height,
    image,
    patterns,
    signal: new AbortController().signal,
    warnings: new Set<string>(),
  };
}

export async function render(request: RenderRequest) {
  if (request.action === 'pdf') {
    const { exportPDF } = await import('./pdf');
    return exportPDF(request);
  }
  const book = openBook(request);
  const bytes = book.original;
  const task = bytes ? await getPDF(bytes, request.action) : undefined;
  try {
    const pdf = await task?.promise;
    book.validate(pdf?.numPages);
    if (request.action === 'inspect') {
      const { inspectPages } = await import('./inspect');
      return await inspectPages(book, pdf);
    }
    if (request.action === 'text') {
      const { textPages } = await import('./text');
      return await textPages(book, pdf);
    }
    const { renderPages } = await import('./paint');
    if (!pdf) return await renderPages(book, request.width, pdf, request.batchSize);
    // PDF.js completes the page even when a scan is omitted. In this one-shot
    // renderer, translate only its image warnings. Never forward document text.
    const warn = console.warn;
    console.warn = (message: unknown) => {
      const warnings = previewWarnings.getStore() ?? book.warnings;
      if (message === 'Warning: Image exceeded maximum allowed size and was removed.')
        warnings.add('A PDF image over 16 megapixels was omitted. Export the original PDF to see it.');
      else if (typeof message === 'string' && /^Warning: Unable to decode (?:inline )?image/.test(message))
        warnings.add('A PDF image could not be decoded.');
    };
    try {
      return await renderPages(book, request.width, pdf, request.batchSize);
    } finally {
      console.warn = warn;
    }
  } finally {
    await task?.destroy();
  }
}
