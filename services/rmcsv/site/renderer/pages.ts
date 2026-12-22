import { readFile } from 'node:fs/promises';
import { isRecord } from '../src/protocol/types';
import { DocumentTemplates } from '../src/render/templates';
import { documentPages } from '../src/viewer/pages';

export interface RenderRequest {
  id: string;
  pages: number[];
  data: Map<string, Uint8Array<ArrayBuffer>>;
  paths: string[];
  action: 'render' | 'text' | 'pdf';
  width: number;
}
export const pointsPerUnit = 0.317180616;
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

async function getPDF(bytes: Uint8Array<ArrayBuffer>) {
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
    disableAutoFetch: true,
    disableStream: true,
    disableRange: true,
    isOffscreenCanvasSupported: false,
    isImageDecoderSupported: false,
    maxImageSize: 16_000_000,
    canvasMaxAreaInBytes: 64_000_000,
    verbosity: 0,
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
export function openBook(request: RenderRequest, pdfCount = 0) {
  const { id, data, paths } = request;
  const content = json(data.get(id + '.content'), 16 << 20);
  const templateBytes = data.get(id + '.pagedata');
  if (templateBytes && templateBytes.length > 2 << 20) throw Error();
  const templates = utf8.decode(templateBytes).split(/\r?\n/, 20_000);
  const sheets = documentPages(content, id, paths, pdfCount, templates);
  const pages = request.pages.length ? request.pages : sheets.map((_, index) => index + 1);
  if (pages.some((number) => number > sheets.length)) throw Error();
  for (const number of pages) {
    const { scene, sourcePage } = sheets[number - 1];
    if (scene && !data.has(scene)) throw Error();
    if (sourcePage !== null && (sourcePage < 0 || sourcePage >= pdfCount)) throw Error();
  }
  const patterns = new DocumentTemplates(paths, async (path) => json(data.get(path), 1 << 20));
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
    sheets,
    pages,
    data,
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
  const bytes = request.data.get(request.id + '.pdf');
  const task = bytes ? await getPDF(bytes) : undefined;
  try {
    const pdf = await task?.promise;
    const book = openBook(request, pdf?.numPages);
    if (request.action === 'text') {
      const { textPages } = await import('./text');
      return await textPages(book, pdf);
    }
    const { renderPages } = await import('./paint');
    return await renderPages(book, request.width, pdf);
  } finally {
    await task?.destroy();
  }
}
