import type { PDFDocumentLoadingTask, PDFDocumentProxy, PDFPageProxy } from 'pdfjs-dist';
import type { Library, LibraryDocument } from '../library/types';
import { readInParallel } from '../library/relayReads';
import { waitForSignal } from '../lib/waitForSignal';
import { parseJSON } from '../protocol/transport';
import { isRecord } from '../protocol/types';
import { documentPages, thumbnailBlob, type Page } from '../viewer/pages';
import { DocumentTemplates } from './templates';
import { snapshotPNG, takePNG, withPDFBackground } from './png';
import { SceneCache } from './sceneCache';

export type { Page } from '../viewer/pages';
export interface Artwork {
  svg: string;
  width: number;
  height: number;
  warnings: string[];
  documentVisible: boolean;
  sourceX: number;
  sourceY: number;
}
export interface PaintedPage {
  preview?: boolean;
  canvas: HTMLCanvasElement;
  width: number;
  height: number;
  warnings: string[];
}
export interface RenderedDocument {
  originalUnavailable: boolean;
  pages: readonly Page[];
  initialPage: number;
  originalPDF(signal: AbortSignal): Promise<Uint8Array>;
  render(
    index: number,
    targetWidth: number,
    signal: AbortSignal,
    options?: { overlayOnly?: boolean; backgroundOnly?: boolean },
  ): Promise<PaintedPage>;
  renderArtwork(index: number, signal: AbortSignal): Promise<Artwork>;
  /** One-based page numbers in document order. */
  annotatedPages(
    signal: AbortSignal,
    options?: {
      within?: ReadonlySet<number>;
      progress?: (checked: number, total: number) => void;
    },
  ): Promise<number[]>;
  thumbnail(index: number, signal: AbortSignal, detailWidth?: number): Promise<Blob>;
  close(): void;
}
const pointsPerUnit = 0.317180616;
const utf8 = new TextDecoder();
const isSize = (n: unknown): n is number =>
  typeof n === 'number' && Number.isFinite(n) && n > 0 && n <= 100_000;

async function drawBlob(canvas: HTMLCanvasElement, blob: Blob, signal: AbortSignal) {
  signal.throwIfAborted();
  const url = URL.createObjectURL(blob);
  const img = new Image();
  const abort = () => {
    img.removeAttribute('src');
  };
  signal.addEventListener('abort', abort, { once: true });
  try {
    img.src = url;
    await img.decode();
    signal.throwIfAborted();
    canvas.getContext('2d')!.drawImage(img, 0, 0, canvas.width, canvas.height);
  } finally {
    signal.removeEventListener('abort', abort);
    URL.revokeObjectURL(url);
  }
}
function surface(width: number, height: number, requested: number): HTMLCanvasElement {
  if (!isSize(width) || !isSize(height) || !Number.isFinite(requested) || requested <= 0)
    throw Error('Invalid page size.');
  const scale = Math.min(
    requested / width,
    8192 / width,
    8192 / height,
    Math.sqrt(8_000_000 / (width * height)),
  );
  const canvas = document.createElement('canvas');
  canvas.width = Math.max(1, Math.round(width * scale));
  canvas.height = Math.max(1, Math.round(height * scale));
  return canvas;
}
function imageType(path: string) {
  return (
    { png: 'image/png', jpg: 'image/jpeg', jpeg: 'image/jpeg', webp: 'image/webp' } as Record<string, string>
  )[path.split('.').at(-1)?.toLowerCase() ?? ''];
}
function numberAt(v: unknown) {
  return isRecord(v) && 'value' in v ? v.value : v;
}

export async function openDocument(
  library: Library,
  doc: LibraryDocument,
  signal: AbortSignal,
): Promise<RenderedDocument> {
  const stop = new AbortController();
  const life = AbortSignal.any([signal, stop.signal]);
  const paths = library.files(doc.id);
  const hasPDF = paths.includes(doc.id + '.pdf');
  let loading: PDFDocumentLoadingTask | undefined, pdf: PDFDocumentProxy | undefined;
  const scenes = new SceneCache(life);
  function close() {
    stop.abort();
  }
  const destroy = () => {
    if (loading) void loading.destroy().catch(() => {});
  };
  life.addEventListener('abort', destroy, { once: true });
  async function read(name: string, limit: number, s = life) {
    return library.readFile(doc.id, name, limit, s);
  }
  async function json(name: string, limit: number, s = life) {
    const bytes = await read(name, limit, s);
    try {
      return parseJSON(bytes);
    } finally {
      bytes.fill(0);
    }
  }
  async function pageTemplates() {
    const name = doc.id + '.pagedata';
    if (!paths.includes(name)) return [];
    const bytes = await read(name, 2 << 20);
    try {
      return utf8.decode(bytes).split(/\r?\n/);
    } finally {
      bytes.fill(0);
    }
  }
  try {
    const [contentValue, templates] = await Promise.all([
      json(doc.id + '.content', 16 << 20),
      pageTemplates(),
    ]);
    const content = isRecord(contentValue) ? contentValue : {};
    if (hasPDF) {
      try {
        const { openPDFData } = await import('./pdfData');
        const bytes = await read(doc.id + '.pdf', 256 << 20);
        try {
          life.throwIfAborted();
          loading = openPDFData(bytes);
          pdf = await waitForSignal(loading.promise, life);
        } finally {
          if (bytes.byteLength) bytes.fill(0);
        }
      } catch {
        // Native pages can still have usable saved previews while the PDF is unavailable.
        life.throwIfAborted();
      }
    }
    life.throwIfAborted();
    const pages = documentPages(content, doc.id, paths, pdf?.numPages ?? 0, templates);
    if (!pages.length && hasPDF && !pdf) throw Error('Could not open the original PDF.');
    const lastOpened = numberAt(isRecord(content.cPages) ? content.cPages.lastOpened : undefined);
    let initialPage = pages.findIndex((p) => p.id === lastOpened);
    if (initialPage < 0) {
      const n = Number(doc.lastOpenedPage ?? content.lastOpenedPage);
      initialPage = Number.isSafeInteger(n) && n >= 0 && n < pages.length ? n : 0;
    }
    const portrait = numberAt(content.orientation) !== 'landscape';
    const deviceWidth = isSize(content.customZoomPageWidth)
      ? content.customZoomPageWidth
      : portrait
        ? 1404
        : 1872;
    const deviceHeight = isSize(content.customZoomPageHeight)
      ? content.customZoomPageHeight
      : portrait
        ? 1872
        : 1404;
    const resolvePage = (index: number) => {
      if (!Number.isInteger(index) || !pages[index]) throw Error('Unknown page.');
      return pages[index];
    };
    async function background(page: Page): Promise<PDFPageProxy | null> {
      if (page.sourcePage === null) return null;
      if (!pdf || page.sourcePage < 0 || page.sourcePage >= pdf.numPages)
        throw Error('The original PDF background is unavailable.');
      return pdf.getPage(page.sourcePage + 1);
    }
    let patterns: DocumentTemplates | undefined;
    const images = new Map<string, string[]>();
    for (const path of paths) {
      if (!path.startsWith(doc.id + '/') || !imageType(path)) continue;
      const name = path.split('/').at(-1)!;
      const group = images.get(name) ?? [];
      group.push(path);
      images.set(name, group);
    }
    let renderer: Promise<ReturnType<typeof import('./native').createNativeRenderer>> | undefined;
    function readNative(page: Page, w: number, h: number, signal: AbortSignal) {
      const scene = page.scene;
      if (!scene) return null;
      return scenes.get(page, signal, async (s) => {
        renderer ??= import('./native').then(({ createNativeRenderer }) => createNativeRenderer(life));
        const renderScene = await renderer;
        const bytes = await read(scene, 8 << 20, s);
        try {
          s.throwIfAborted();
          return await renderScene(bytes, {
            sourcePage: page.sourcePage !== null,
            width: w,
            height: h,
            signal: s,
            loadImage: async (name, requestSignal) => {
              const candidates = images.get(name) ?? [];
              const local = candidates.filter((p) => p.startsWith(doc.id + '/' + page.id + '/'));
              const group = local.length ? local : candidates;
              if (group.length !== 1) return null;
              const path = group[0],
                bytes = await read(path, 8 << 20, requestSignal ?? s);
              try {
                return new Blob([bytes], { type: imageType(path) });
              } finally {
                bytes.fill(0);
              }
            },
          });
        } finally {
          if (bytes.byteLength) bytes.fill(0);
        }
      });
    }
    async function artwork(
      index: number,
      s: AbortSignal,
      source: PDFPageProxy | null,
      onlyBackground = false,
    ): Promise<Artwork> {
      const page = resolvePage(index),
        view = source?.getViewport({ scale: 1 });
      const w = view ? view.width / pointsPerUnit : deviceWidth,
        h = view ? view.height / pointsPerUnit : deviceHeight;
      const native = await readNative(page, w, h, s);
      s.throwIfAborted();
      const warnings = [...(native?.warnings ?? [])];
      const width = native?.width ?? w,
        height = native?.height ?? h;
      // The tablet-paper PDF renderer rounds its sheet to whole points and
      // centres the native ink horizontally at its original physical scale.
      const sheetWidth = source ? width * pointsPerUnit : Math.round(width * pointsPerUnit);
      const sheetHeight = source ? height * pointsPerUnit : Math.round(height * pointsPerUnit);
      const viewWidth = sheetWidth / pointsPerUnit,
        viewHeight = sheetHeight / pointsPerUnit;
      let pattern = '';
      if (
        native?.backgroundVisible !== false &&
        !source &&
        page.template &&
        page.template.toLowerCase() !== 'blank'
      ) {
        try {
          patterns ??= new DocumentTemplates(paths, (path, signal) => json(path, 1 << 20, signal));
          pattern = await patterns.render(page.template, viewWidth, viewHeight, s);
        } catch {
          s.throwIfAborted();
          warnings.push('The page template could not be rendered.');
        }
      }
      const ink =
        native && !onlyBackground ? (await native.blob.text()).replace(/^\s*<\?xml[^>]*>\s*/, '') : '';
      s.throwIfAborted();
      return {
        sourceX: (native?.offsetX ?? 0) * pointsPerUnit,
        sourceY: (native?.offsetY ?? 0) * pointsPerUnit,
        documentVisible: native?.documentVisible ?? true,
        width: sheetWidth,
        height: sheetHeight,
        warnings,
        svg: `<svg xmlns="http://www.w3.org/2000/svg" width="${sheetWidth}" height="${sheetHeight}" viewBox="0 0 ${viewWidth} ${viewHeight}">${source ? '' : '<rect width="100%" height="100%" fill="white"/>'}${pattern}${source ? ink : `<g transform="translate(${(viewWidth - width) / 2} 0)">${ink}</g>`}</svg>`,
      };
    }
    async function preview(page: Page, s: AbortSignal) {
      if (!page.thumbnail) throw Error('No saved tablet preview is available.');
      const bytes = await read(page.thumbnail, 4 << 20, s);
      try {
        return thumbnailBlob(bytes);
      } finally {
        bytes.fill(0);
      }
    }
    const reader: RenderedDocument = {
      originalUnavailable: hasPDF && !pdf,
      pages,
      initialPage,
      close,
      async originalPDF(request) {
        const s = AbortSignal.any([life, request]);
        s.throwIfAborted();
        // PDF.js holds the verified original in its worker. getData returns a
        // copy, so the exporter can clear its buffer without closing the viewer.
        if (!pdf) return read(doc.id + '.pdf', 256 << 20, s);
        const bytes = await pdf.getData();
        if (s.aborted) {
          bytes.fill(0);
          s.throwIfAborted();
        }
        return bytes;
      },
      async renderArtwork(index, s) {
        s = AbortSignal.any([life, s]);
        s.throwIfAborted();
        return artwork(index, s, await background(resolvePage(index)));
      },
      async annotatedPages(signal, { within, progress } = {}) {
        signal.throwIfAborted();
        life.throwIfAborted();
        const candidates: number[] = [];
        pages.forEach((page, i) => {
          if (page.scene && (!within || within.has(i + 1))) candidates.push(i + 1);
        });
        const pending = candidates.filter((n) => scenes.hasMarks(pages[n - 1]) === undefined);
        let checked = 0;
        await readInParallel(pending.length, 2, AbortSignal.any([life, signal]), async (i, s) => {
          const page = pages[pending[i] - 1];
          const view = (await background(page))?.getViewport({ scale: 1 });
          await readNative(
            page,
            view ? view.width / pointsPerUnit : deviceWidth,
            view ? view.height / pointsPerUnit : deviceHeight,
            s,
          );
          progress?.(++checked, pending.length);
        });
        // Page order matters when expanding matches to include neighboring pages.
        return candidates.filter((n) => scenes.hasMarks(pages[n - 1]));
      },
      async thumbnail(index, s, detailWidth) {
        s = AbortSignal.any([life, s]);
        const page = resolvePage(index);
        if (!detailWidth && page.thumbnail)
          try {
            return await preview(page, s);
          } catch {
            s.throwIfAborted();
          }
        const { canvas } = await reader.render(index, detailWidth ?? 128, s);
        return takePNG(canvas, s);
      },
      async render(index, targetWidth, s, options = {}) {
        const page = resolvePage(index);
        s = AbortSignal.any([s, life]);
        s.throwIfAborted();
        let canvas: HTMLCanvasElement | undefined;
        try {
          const source = await background(page);
          const art = await artwork(index, s, source, options.backgroundOnly);
          canvas = surface(art.width, art.height, targetWidth);
          if (source && art.documentVisible && !options.overlayOnly) {
            const scale = canvas.width / art.width;
            // PDF.js paints the original CropBox at the actual zoom and device pixel ratio.
            const task = source.render({
              canvas,
              viewport: source.getViewport({ scale }),
              transform: [1, 0, 0, 1, art.sourceX * scale, art.sourceY * scale],
            });
            const cancel = () => task.cancel();
            s.addEventListener('abort', cancel, { once: true });
            try {
              await task.promise;
              s.throwIfAborted();
            } finally {
              s.removeEventListener('abort', cancel);
            }
          }
          if (!options.overlayOnly && (!source || !art.documentVisible)) {
            const ctx = canvas.getContext('2d')!;
            ctx.fillStyle = 'white';
            ctx.fillRect(0, 0, canvas.width, canvas.height);
          }
          // A native PDF sheet without a scene has no SVG overlay to decode.
          if (!source || (page.scene && !options.backgroundOnly)) {
            // Set the intrinsic SVG raster size before decode. Its viewBox stays in pen coordinates.
            let svg = art.svg;
            // An SVG image blends within its own surface. Include the PDF backdrop when it participates in a highlight.
            if (
              source &&
              art.documentVisible &&
              !options.overlayOnly &&
              svg.includes('style="mix-blend-mode:darken"')
            ) {
              svg = await withPDFBackground(svg, await snapshotPNG(canvas, s), s);
            }
            svg = svg.replace(
              /^(<svg [^>]*?)width="[^"]+" height="[^"]+"/,
              '$1width="' + canvas.width + '" height="' + canvas.height + '"',
            );
            await drawBlob(canvas, new Blob([svg], { type: 'image/svg+xml' }), s);
          }
          return { canvas, width: art.width, height: art.height, warnings: art.warnings };
        } catch (error) {
          if (canvas) canvas.width = 0;
          s.throwIfAborted();
          if (options.overlayOnly || options.backgroundOnly || !page.thumbnail) throw error;
          const blob = await preview(page, s);
          const buffer = await blob.slice(16, 24).arrayBuffer(),
            dv = new DataView(buffer);
          const w = dv.getUint32(0),
            h = dv.getUint32(4);
          const fallback = surface(w, h, targetWidth);
          try {
            await drawBlob(fallback, blob, s);
            return {
              canvas: fallback,
              preview: true,
              width: w,
              height: h,
              warnings: ['This sheet is shown using its saved tablet preview.'],
            };
          } catch (cause) {
            fallback.width = 0;
            throw cause;
          }
        }
      },
    };
    life.throwIfAborted();
    return reader;
  } catch (error) {
    close();
    throw error;
  }
}
