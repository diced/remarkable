import type { PDFDocumentLoadingTask, PDFDocumentProxy, PDFPageProxy } from 'pdfjs-dist';
import type { Library, LibraryDocument } from '../library/types';
import { parseJSON } from '../protocol/transport';
import { isRecord } from '../protocol/types';
import { documentPages, thumbnailBlob, type Page } from '../viewer/pages';
import { stockTemplate, templateSVG } from './templates';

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
  canvas: HTMLCanvasElement;
  width: number;
  height: number;
  warnings: string[];
}
export interface RenderedDocument {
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
  hasAnnotations(index: number, signal: AbortSignal): Promise<boolean>;
  thumbnail(index: number, signal: AbortSignal): Promise<Blob>;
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
function embeddedTemplate(paths: string[], name: string) {
  if (!name || name.includes('/')) return null;
  const matches = paths.filter((p) => p.split('/').at(-1) === name + '.template');
  if (matches.length > 1) throw Error('Multiple templates share this name.');
  return matches[0];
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
  let loading: PDFDocumentLoadingTask | undefined, pdf: PDFDocumentProxy | undefined, pdfError: unknown;
  const cache = new Map<string, Awaited<ReturnType<(typeof import('./native'))['renderNativeScene']>>>();
  let cachedBytes = 0;
  function close() {
    stop.abort();
    cache.clear();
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
  try {
    const contentValue = await json(doc.id + '.content', 16 << 20);
    const content = isRecord(contentValue) ? contentValue : {};
    if (hasPDF) {
      try {
        const { openPDFData } = await import('./pdfData');
        const bytes = await read(doc.id + '.pdf', 256 << 20);
        try {
          life.throwIfAborted();
          loading = openPDFData(bytes);
          pdf = await loading.promise;
        } finally {
          if (bytes.byteLength) bytes.fill(0);
        }
      } catch (error) {
        life.throwIfAborted();
        pdfError = error;
      }
    }
    let templates: string[] = [];
    if (paths.includes(doc.id + '.pagedata')) {
      const bytes = await read(doc.id + '.pagedata', 2 << 20);
      try {
        templates = utf8.decode(bytes).split(/\r?\n/);
      } finally {
        bytes.fill(0);
      }
    }
    life.throwIfAborted();
    const pages = documentPages(content, doc.id, paths, pdf?.numPages ?? 0, templates);
    if (!pages.length && pdfError) throw Error('Could not open the original PDF.');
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
    const images = new Map<string, string[]>();
    for (const path of paths) {
      if (!path.startsWith(doc.id + '/') || !imageType(path)) continue;
      const name = path.split('/').at(-1)!;
      const group = images.get(name) ?? [];
      group.push(path);
      images.set(name, group);
    }
    async function readNative(page: Page, w: number, h: number, s: AbortSignal) {
      if (!page.scene) return null;
      const saved = cache.get(page.id);
      if (saved) {
        s.throwIfAborted();
        cache.delete(page.id);
        cache.set(page.id, saved);
        return saved;
      }
      const { renderNativeScene } = await import('./native');
      const bytes = await read(page.scene, 8 << 20, s);
      try {
        s.throwIfAborted();
        const drawing = await renderNativeScene(bytes, {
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
        s.throwIfAborted();
        if (drawing.blob.size <= 16 << 20 && !cache.has(page.id)) {
          cache.set(page.id, drawing);
          cachedBytes += drawing.blob.size;
          while (cache.size > 8 || cachedBytes > 24 << 20) {
            const old = cache.entries().next().value;
            if (!old) break;
            cachedBytes -= old[1].blob.size;
            cache.delete(old[0]);
          }
        }
        return drawing;
      } finally {
        bytes.fill(0);
      }
    }
    async function artwork(
      index: number,
      s: AbortSignal,
      source: PDFPageProxy | null,
      onlyBackground = false,
    ): Promise<Artwork & { hasMarks: boolean }> {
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
          const path = embeddedTemplate(paths, page.template);
          const model = path ? await json(path, 1 << 20, s) : await stockTemplate(page.template);
          pattern = templateSVG(model, viewWidth, viewHeight);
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
        hasMarks: native?.hasMarks ?? false,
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
      async hasAnnotations(index, s) {
        s = AbortSignal.any([life, s]);
        const p = resolvePage(index);
        if (!p.scene) return false;
        const source = await background(p);
        const view = source?.getViewport({ scale: 1 });
        return (
          (
            await readNative(
              p,
              view ? view.width / pointsPerUnit : deviceWidth,
              view ? view.height / pointsPerUnit : deviceHeight,
              s,
            )
          )?.hasMarks ?? false
        );
      },
      async thumbnail(index, s) {
        s = AbortSignal.any([life, s]);
        const page = resolvePage(index);
        if (page.thumbnail)
          try {
            return await preview(page, s);
          } catch {
            s.throwIfAborted();
          }
        const { canvas } = await reader.render(index, 128, s);
        try {
          return await new Promise<Blob>((res, rej) =>
            canvas.toBlob((b) => (b ? res(b) : rej(Error('Could not draw the thumbnail.')))),
          );
        } finally {
          canvas.width = 0;
        }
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
              const url = canvas.toDataURL('image/png');
              svg = svg.replace(
                /^(<svg[^>]*>)/,
                '$1<image width="100%" height="100%" preserveAspectRatio="none" href="' + url + '"/>',
              );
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
