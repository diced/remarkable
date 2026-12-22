import type { PDFDocumentLoadingTask, PDFDocumentProxy, PDFPageProxy } from 'pdfjs-dist';
import type { Library, LibraryDocument } from '../library/types';
import { objectBatchSize, readInParallel } from '../library/relayReads';
import { waitForSignal } from '../lib/waitForSignal';
import { parseJSON } from '../protocol/transport';
import { isRecord } from '../protocol/types';
import { documentPages, thumbnailBlob, type Page } from '../viewer/pages';
import { composeArtwork, pointsPerUnit, sheetSVG, type Artwork, type PaperLayer } from './artwork';
import { DocumentTemplates } from './templates';
import { snapshotPNG, takePNG, withPDFBackground } from './png';
import { paintInk } from './paintInk';
import { SceneCache, ThumbnailCache } from './sceneCache';

export type { Page } from '../viewer/pages';
export type { Artwork } from './artwork';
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
    options?: {
      overlayOnly?: boolean;
      inkPass?: { ink: string; includePaper: boolean };
      omitMarkers?: boolean;
      backgroundOnly?: boolean;
      layer?: PaperLayer;
      fitWidth?: (size: { width: number; height: number }) => number;
    },
  ): Promise<PaintedPage>;
  renderArtwork(index: number, signal: AbortSignal): Promise<Artwork>;
  prepareScenes?(numbers: readonly number[], position: number, signal: AbortSignal): Promise<void> | void;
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
function drawSVG(canvas: HTMLCanvasElement, svg: string, signal: AbortSignal) {
  // Set the intrinsic raster size before decode. The viewBox stays in pen coordinates.
  const scaled = svg.replace(
    /^(<svg [^>]*?)width="[^"]+" height="[^"]+"/,
    '$1width="' + canvas.width + '" height="' + canvas.height + '"',
  );
  return drawBlob(canvas, new Blob([scaled], { type: 'image/svg+xml' }), signal);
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
  options: { cacheThumbnails?: boolean } = {},
): Promise<RenderedDocument> {
  const stop = new AbortController();
  const life = AbortSignal.any([signal, stop.signal]);
  const paths = library.files(doc.id);
  const hasPDF = paths.includes(doc.id + '.pdf');
  let loading: PDFDocumentLoadingTask | undefined, pdf: PDFDocumentProxy | undefined;
  const recentPages = new Set<PDFPageProxy>();
  const scenes = new SceneCache(life);
  const thumbnails = new ThumbnailCache(life, options.cacheThumbnails);
  const sceneReader = library.sceneReader?.(doc.id);
  function close() {
    stop.abort();
  }
  const destroy = () => {
    recentPages.clear();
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
    let pages = documentPages(content, doc.id, paths, 0, templates);
    const modern = isRecord(content.cPages) ? content.cPages.pages : undefined;
    // A nonempty modern list can consist entirely of tombstones. Only an
    // unlisted legacy or pending PDF takes its page count from the original.
    const needsCount = !pages.length && !(Array.isArray(modern) && modern.length);
    const needsPDF = hasPDF && (needsCount || pages.some((page) => page.sourcePage !== null));
    if (needsPDF) {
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
    if (needsCount && hasPDF) {
      if (!pdf) throw Error('Could not open the original PDF.');
      pages = documentPages(content, doc.id, paths, pdf.numPages, templates);
    }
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
    function keepForZoom(page: PDFPageProxy) {
      recentPages.delete(page);
      recentPages.add(page);
      if (recentPages.size > 2) {
        const oldest = recentPages.values().next().value!;
        recentPages.delete(oldest);
        oldest.cleanup();
      }
    }
    const patterns = new DocumentTemplates(paths, (path, signal) => json(path, 1 << 20, signal));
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
        const bytes = sceneReader ? await sceneReader.read(scene, s) : await read(scene, 8 << 20, s);
        try {
          s.throwIfAborted();
          return await renderScene(bytes, {
            sourcePage: page.sourcePage !== null,
            landscape: !portrait,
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
      return composeArtwork({
        width: w,
        height: h,
        native,
        source: !!source,
        backgroundOnly: onlyBackground,
        template: page.template,
        patterns,
        signal: s,
      });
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
    async function prepareScenes(numbers: readonly number[], signal: AbortSignal) {
      if (!sceneReader || numbers.length < 2) return;
      const paths: string[] = [];
      for (const n of numbers) {
        const page = resolvePage(n - 1);
        if (page.scene && !scenes.has(page)) paths.push(page.scene);
      }
      if (paths.length > 1) await sceneReader.prepare(paths, AbortSignal.any([life, signal]));
    }
    const reader: RenderedDocument = {
      originalUnavailable: needsPDF && !pdf,
      pages,
      initialPage,
      close,
      prepareScenes(numbers, position, s) {
        if (position % objectBatchSize === 0 && numbers.length - position > 1)
          return prepareScenes(numbers.slice(position, position + objectBatchSize), s);
      },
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
        const request = AbortSignal.any([life, signal]);
        for (let start = 0; start < pending.length; start += objectBatchSize) {
          const batch = pending.slice(start, start + objectBatchSize);
          await prepareScenes(batch, request);
          await readInParallel(batch.length, 2, request, async (i, s) => {
            const page = pages[batch[i] - 1];
            const view = (await background(page))?.getViewport({ scale: 1 });
            await readNative(
              page,
              view ? view.width / pointsPerUnit : deviceWidth,
              view ? view.height / pointsPerUnit : deviceHeight,
              s,
            );
            progress?.(++checked, pending.length);
          });
        }
        // Page order matters when expanding matches to include neighboring pages.
        return candidates.filter((n) => scenes.hasMarks(pages[n - 1]));
      },
      async thumbnail(index, request, detailWidth) {
        const page = resolvePage(index);
        // An explicit width asks for fresh artwork even at the rail's default 128px.
        const key = index + '/' + (detailWidth ?? 'rail');
        const { blob } = await thumbnails.get(key, request, async (s) => {
          if (detailWidth === undefined && page.thumbnail)
            try {
              return { blob: await preview(page, s) };
            } catch {
              s.throwIfAborted();
            }
          const { canvas, preview: fallback, warnings } = await reader.render(index, detailWidth ?? 128, s);
          return { blob: await takePNG(canvas, s), fallback: fallback || warnings.length > 0 };
        });
        return blob;
      },
      async render(index, targetWidth, s, options = {}) {
        const page = resolvePage(index);
        s = AbortSignal.any([s, life]);
        s.throwIfAborted();
        let canvas: HTMLCanvasElement | undefined;
        try {
          const source = await background(page);
          const art = await artwork(index, s, source, options.backgroundOnly);
          s.throwIfAborted();
          canvas = surface(art.width, art.height, options.fitWidth?.(art) ?? targetWidth);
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
              // Only viewer canvases request fitWidth. Keep two recent sheets
              // for zoom without letting thumbnails or exports displace them.
              if (options.fitWidth) keepForZoom(source);
            } finally {
              s.removeEventListener('abort', cancel);
              // PDF.js defers cleanup while another render is in flight.
              if (!recentPages.has(source)) source.cleanup();
            }
          }
          if (!options.overlayOnly && (!source || !art.documentVisible)) {
            const ctx = canvas.getContext('2d')!;
            ctx.fillStyle = 'white';
            ctx.fillRect(0, 0, canvas.width, canvas.height);
          }
          // A native PDF sheet without a scene has no SVG overlay to decode.
          if (!source || (page.scene && !options.backgroundOnly)) {
            const paint = (svg: string) => drawSVG(canvas!, svg, s);
            const ink = art.ink;
            // SVG masks isolate their contents from lower layers. On an
            // opaque sheet, blend each marker with the pixels below.
            if (options.inkPass) {
              const paper = options.inkPass.includePaper ? (art.pattern ?? '') + (art.typed ?? '') : '';
              await paint(sheetSVG(art, paper + options.inkPass.ink));
            } else if (
              !options.overlayOnly &&
              !options.layer &&
              !options.omitMarkers &&
              ink?.includes('style="mix-blend-mode:darken"') &&
              ((source && art.documentVisible) || ink.includes('<mask '))
            ) {
              const paper = (art.pattern ?? '') + (art.typed ?? '');
              if (paper) await paint(sheetSVG(art, paper));
              if (!(await paintInk(canvas.getContext('2d')!, art, s))) {
                art.warnings.push('Deeply nested erasers may affect highlighted text.');
                await paint(await withPDFBackground(sheetSVG(art, ink), await snapshotPNG(canvas, s), s));
              }
            } else {
              let svg = options.layer ? sheetSVG(art, art[options.layer] ?? '') : art.svg;
              if (options.omitMarkers)
                svg = svg.replaceAll('style="mix-blend-mode:darken"', 'visibility="hidden"');
              await paint(svg);
            }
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
          const fallback = surface(w, h, options.fitWidth?.({ width: w, height: h }) ?? targetWidth);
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
