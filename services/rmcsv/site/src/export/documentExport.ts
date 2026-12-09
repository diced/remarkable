import {
  degrees,
  PDFDocument,
  PDFName,
  PDFNumber,
  clip,
  endPath,
  pushGraphicsState,
  rectangle,
  type PDFPage,
} from 'pdf-lib';
import { storedZip } from '../library/zip';
import type { Library, LibraryDocument } from '../library/types';
import { bindLinks, prepareLinks } from '../pdf-tools/pdfToolsLinks';
import type { Artwork, RenderedDocument } from '../render/pages';
import { drawVectorPage, embedArtworkImages, vectorArtwork } from './vectorPage';

export type { RenderedDocument } from '../render/pages';
export type ExportFormat = 'pdf' | 'zip' | 'png' | 'svg' | 'rmdoc' | 'original-pdf' | 'epub';
export type ExportResult = { blob: Blob; filename: string; warnings: string[] };
const limit = 256 << 20;
const rasterWidth = 2560;

export function fileStem(title: string) {
  return (
    title
      .replace(/[^\p{L}\p{N}\s_()-]/gu, '_')
      .trim()
      .slice(0, 100) || 'notebook'
  );
}

async function imageBytes(canvas: HTMLCanvasElement): Promise<Uint8Array<ArrayBuffer>> {
  try {
    const blob = await new Promise<Blob>((resolve, reject) => {
      canvas.toBlob(
        (value) => (value ? resolve(value) : reject(Error('The browser could not encode this page.'))),
        'image/png',
      );
    });
    return new Uint8Array(await blob.arrayBuffer());
  } finally {
    canvas.width = 0;
    canvas.height = 0;
  }
}

async function dataURL(bytes: Uint8Array<ArrayBuffer>) {
  const blob = new Blob([bytes], { type: 'image/png' });
  bytes.fill(0);
  return new Promise<string>((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () =>
      typeof reader.result === 'string' ? resolve(reader.result) : reject(Error('Invalid PDF page image.'));
    reader.onerror = () => reject(Error('Could not encode the PDF background.'));
    reader.readAsDataURL(blob);
  });
}

// Place a display-oriented transparent overlay in the PDF's unrotated user space.
// PDF.js displays the intersection of CropBox and MediaBox, including box offsets.
function visibleBox(page: PDFPage) {
  const crop = page.getCropBox(),
    media = page.getMediaBox();
  const x = Math.max(crop.x, media.x),
    y = Math.max(crop.y, media.y);
  const w = Math.min(crop.x + crop.width, media.x + media.width) - x;
  const h = Math.min(crop.y + crop.height, media.y + media.height) - y;
  return w > 0 && h > 0 ? { x, y, width: w, height: h } : media;
}
function overlayPlacement(page: PDFPage) {
  const box = visibleBox(page);
  const { width, height } = box;
  switch (((page.getRotation().angle % 360) + 360) % 360) {
    case 0:
      return box;
    case 90:
      return { x: box.x + width, y: box.y, width: height, height: width, rotate: degrees(90) };
    case 180:
      return { ...box, x: box.x + width, y: box.y + height, rotate: degrees(180) };
    case 270:
      return { x: box.x, y: box.y + height, width: height, height: width, rotate: degrees(270) };
    default:
      throw Error('This PDF page has an unsupported rotation.');
  }
}

// Keep the original PDF text, images and links when handwriting extends a sheet.
function extendSheet(page: PDFPage, art: Artwork) {
  const box = visibleBox(page),
    display = overlayPlacement(page);
  const unit = page.node.lookupMaybe(PDFName.of('UserUnit'), PDFNumber)?.asNumber() ?? 1;
  const left = art.sourceX / unit,
    top = art.sourceY / unit;
  const right = Math.max(0, art.width / unit - display.width - left);
  const bottom = Math.max(0, art.height / unit - display.height - top);
  if (Math.max(left, top, right, bottom) < 0.01) return;
  // In unrotated page user space these are the margins at left, bottom, right, top.
  const margins = [left, bottom, right, top];
  const turn = ('rotate' in display ? display.rotate.angle : 0) / 90;
  const [l, b, r, t] = margins.map((_, i) => margins[(i + 4 - turn) % 4]);
  const ctx = page.doc.context;
  page.node.normalize();
  page.node.wrapContentStreams(
    ctx.register(
      ctx.contentStream([
        pushGraphicsState(),
        rectangle(box.x, box.y, box.width, box.height),
        clip(),
        endPath(),
      ]),
    ),
    ctx.getPopGraphicsStateContentStream(),
  );
  page.setMediaBox(box.x - l, box.y - b, box.width + l + r, box.height + b + t);
  page.setCropBox(box.x - l, box.y - b, box.width + l + r, box.height + b + t);
}

async function readArtwork(book: RenderedDocument, index: number, signal: AbortSignal) {
  try {
    return await book.renderArtwork(index, signal);
  } catch {
    signal.throwIfAborted();
    return null;
  }
}

type SourcePDF = {
  input: PDFDocument;
  originalPages: Map<number, number>;
  links: ReturnType<typeof prepareLinks>;
  release: () => void;
};
async function openSource(
  library: Library,
  doc: LibraryDocument,
  book: RenderedDocument,
  selected: number[],
  signal: AbortSignal,
  warn: (messages: string[]) => void,
): Promise<SourcePDF | undefined> {
  if (!selected.some((n) => book.pages[n - 1].sourcePage !== null)) return;
  const bytes = await library.readFile(doc.id, doc.id + '.pdf', limit, signal);
  try {
    const input = await PDFDocument.load(bytes, { updateMetadata: false });
    const originalPages = new Map<number, number>();
    for (const n of selected) {
      signal.throwIfAborted();
      const sheet = book.pages[n - 1],
        index = sheet.sourcePage;
      if (index === null) continue;
      if (sheet.annotated) {
        const artwork = await readArtwork(book, n - 1, signal);
        if (!artwork) continue;
        warn(artwork.warnings);
        // Hidden PDF content must also disappear from text extraction and links.
        if (!artwork.documentVisible) continue;
      }
      originalPages.set(n, index + 1);
    }
    signal.throwIfAborted();
    return {
      input,
      originalPages,
      links: prepareLinks(input, [...originalPages.values()]),
      release: () => bytes.fill(0),
    };
  } catch (error) {
    bytes.fill(0);
    throw error;
  }
}

type Progress = (done: number, total: number) => void;
async function pdfBytes(
  book: RenderedDocument,
  pages: number[],
  source: SourcePDF | undefined,
  signal: AbortSignal,
  warn: (messages: string[]) => void,
  progress: Progress,
) {
  signal.throwIfAborted();
  const output = await PDFDocument.create();
  const sourceNumbers = pages.flatMap((n) => {
    const original = source?.originalPages.get(n);
    return original === undefined ? [] : [original];
  });
  const copies = source
    ? await output.copyPages(
        source.input,
        sourceNumbers.map((n) => n - 1),
      )
    : [];
  let copyIndex = 0;
  let embeddedSize = 0;
  for (const [position, number] of pages.entries()) {
    signal.throwIfAborted();
    const index = number - 1,
      sheet = book.pages[index];
    const page = source?.originalPages.has(number) ? copies[copyIndex++] : undefined;
    if (page) output.addPage(page);
    if (!page || sheet.annotated) {
      const art = await readArtwork(book, index, signal);
      if (art) {
        warn(art.warnings);
        if (page) extendSheet(page, art);
      }
      if (art && (page || sheet.sourcePage === null || !art.documentVisible)) {
        const form = vectorArtwork(art.svg);
        const images = form ? await embedArtworkImages(output, form.images, signal) : null;
        if (form && images) {
          embeddedSize += form.size;
          if (embeddedSize > limit) throw Error('This PDF exceeds the 256 MiB browser export limit.');
          const target = page ?? output.addPage([art.width, art.height]);
          drawVectorPage(
            target,
            form,
            page ? overlayPlacement(page) : { x: 0, y: 0, width: art.width, height: art.height },
            images,
          );
          progress(position + 1, pages.length);
          continue;
        }
      }
      warn(['Complex page artwork is rasterized in this PDF.']);
      const result = await book.render(index, rasterWidth, signal, { overlayOnly: !!page });
      warn(result.warnings);
      const bytes = await imageBytes(result.canvas);
      try {
        signal.throwIfAborted();
        embeddedSize += bytes.length;
        if (embeddedSize > limit) throw Error('This PDF exceeds the 256 MiB browser export limit.');
        const png = await output.embedPng(bytes);
        const dest = page ?? output.addPage([result.width, result.height]);
        dest.drawImage(
          png,
          page ? overlayPlacement(page) : { x: 0, y: 0, width: result.width, height: result.height },
        );
      } finally {
        bytes.fill(0);
      }
    }
    progress(position + 1, pages.length);
  }
  if (source) bindLinks(output, copies, sourceNumbers, source.links, new Map());
  signal.throwIfAborted();
  const result = new Uint8Array(await output.save());
  signal.throwIfAborted();
  if (result.length > limit) throw Error('This PDF exceeds the 256 MiB browser export limit.');
  return result;
}

async function svgBytes(
  book: RenderedDocument,
  index: number,
  signal: AbortSignal,
  warn: (messages: string[]) => void,
) {
  const art = await book.renderArtwork(index, signal);
  warn(art.warnings);
  if (book.pages[index].sourcePage === null || !art.documentVisible) return new TextEncoder().encode(art.svg);
  const background = await book.render(index, rasterWidth, signal, { backgroundOnly: true });
  warn(background.warnings);
  const url = await dataURL(await imageBytes(background.canvas));
  signal.throwIfAborted();
  const xml = new DOMParser().parseFromString(art.svg, 'image/svg+xml');
  const svg = xml.documentElement;
  if (svg.localName !== 'svg' || svg.namespaceURI !== 'http://www.w3.org/2000/svg')
    throw Error('The page artwork could not be exported.');
  const box = (svg.getAttribute('viewBox') ?? '')
    .trim()
    .split(/[\s,]+/)
    .map(Number);
  const [x, y, width, height] =
    box.length === 4 && box.every(Number.isFinite) ? box : [0, 0, art.width, art.height];
  const image = xml.createElementNS(svg.namespaceURI, 'image');
  for (const [key, value] of Object.entries({ x, y, width, height, href: url, preserveAspectRatio: 'none' }))
    image.setAttribute(key, String(value));
  svg.prepend(image);
  return new TextEncoder().encode(new XMLSerializer().serializeToString(xml));
}

export async function exportDocument(
  library: Library,
  doc: LibraryDocument,
  book: RenderedDocument | null,
  format: ExportFormat,
  pages: number[],
  signal: AbortSignal,
  progress: Progress = () => {},
): Promise<ExportResult> {
  signal.throwIfAborted();
  const title = fileStem(doc.title);
  if (format === 'rmdoc' || format === 'original-pdf' || format === 'epub') {
    const original = format === 'original-pdf' ? true : format === 'epub' ? 'epub' : false;
    const blob = await library.download(doc.id, original, signal);
    signal.throwIfAborted();
    return { blob, filename: title + '.' + (format === 'original-pdf' ? 'pdf' : format), warnings: [] };
  }
  if (
    !book ||
    !pages.length ||
    pages.length > 20000 ||
    pages.some((n) => !Number.isSafeInteger(n) || n < 1 || n > book.pages.length)
  )
    throw Error('Select valid pages to export.');
  const messages = new Set<string>();
  const warn = (warnings: string[]) => {
    for (const message of warnings) messages.add(message);
  };
  const source =
    format === 'pdf' || format === 'zip'
      ? await openSource(library, doc, book, pages, signal, warn)
      : undefined;
  try {
    if (format === 'pdf') {
      const bytes = await pdfBytes(book, pages, source, signal, warn, progress);
      const blob = new Blob([bytes], { type: 'application/pdf' });
      bytes.fill(0);
      return { blob, filename: title + '.pdf', warnings: [...messages] };
    }
    const suffix = format === 'zip' ? 'pdf' : format;
    const places = String(book.pages.length).length;
    const members = pages.map((n) => ({
      number: n,
      path: title + '-p' + String(n).padStart(places, '0') + '.' + suffix,
    }));
    let total = 0,
      done = 0;
    const render = async ({ number }: { number: number }) => {
      signal.throwIfAborted();
      let bytes: Uint8Array<ArrayBuffer>;
      if (format === 'zip') bytes = await pdfBytes(book, [number], source, signal, warn, () => {});
      else if (format === 'svg') bytes = await svgBytes(book, number - 1, signal, warn);
      else {
        const result = await book.render(number - 1, rasterWidth, signal);
        warn(result.warnings);
        bytes = await imageBytes(result.canvas);
      }
      signal.throwIfAborted();
      total += bytes.length;
      if (total > limit) throw Error('This selection exceeds the 256 MiB browser export limit.');
      progress(++done, pages.length);
      return bytes;
    };
    if (members.length === 1 && format !== 'zip') {
      const bytes = await render(members[0]);
      const blob = new Blob([bytes], { type: format === 'svg' ? 'image/svg+xml' : 'image/png' });
      bytes.fill(0);
      return { blob, filename: members[0].path, warnings: [...messages] };
    }
    const blob = await storedZip(members, render);
    return {
      blob: blob.slice(0, blob.size, 'application/zip'),
      filename: title + '-' + suffix + '.zip',
      warnings: [...messages],
    };
  } finally {
    source?.release();
  }
}
