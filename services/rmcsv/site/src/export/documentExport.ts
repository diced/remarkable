import { downloadBlob, fileStem } from '../library/download';
import {
  degrees,
  PDFDocument,
  PDFName,
  PDFNumber,
  clip,
  endPath,
  pushGraphicsState,
  rectangle,
  PDFPage,
  PDFObjectCopier,
} from 'pdf-lib';
import { storedZip } from '../library/zip';
import type { Library, LibraryDocument } from '../library/types';
import { bindLinks, sourceLinks } from '../pdf-tools/pdfToolsLinks';
import { takePNG, withPDFBackground } from '../render/png';
import type { Artwork, RenderedDocument } from '../render/pages';
import { drawVectorPage, embedArtworkImages, vectorArtwork } from './vectorPage';

export type { RenderedDocument } from '../render/pages';
export type ExportFormat = 'pdf' | 'zip' | 'png' | 'svg' | 'rmdoc' | 'original-pdf' | 'epub';
export type ExportResult = { blob: Blob; filename: string; warnings: string[] };
const limit = 256 << 20;
const rasterWidth = 2560;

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

type PDFBook = Pick<RenderedDocument, 'pages' | 'renderArtwork' | 'render'>;
async function readArtwork(book: PDFBook, index: number, signal: AbortSignal) {
  try {
    return await book.renderArtwork(index, signal);
  } catch {
    signal.throwIfAborted();
    return null;
  }
}

export function sourceDimensions(page: PDFPage) {
  const display = overlayPlacement(page);
  const unit = page.node.lookupMaybe(PDFName.of('UserUnit'), PDFNumber)?.asNumber() ?? 1;
  return { width: display.width * unit, height: display.height * unit };
}

type SourcePDF = Awaited<ReturnType<typeof openSource>>;
export async function openSource(bytes: Uint8Array, signal: AbortSignal) {
  try {
    signal.throwIfAborted();
    const input = await PDFDocument.load(bytes, { updateMetadata: false });
    await input.flush();
    return { input, ...sourceLinks(input), release: () => bytes.fill(0) };
  } catch (error) {
    bytes.fill(0);
    throw error;
  }
}

type Progress = (done: number, total: number) => void;
export async function pdfBytes(
  book: PDFBook,
  pages: number[],
  source: SourcePDF | undefined,
  signal: AbortSignal,
  warn: (messages: string[]) => void,
  progress: Progress,
  options: { maxBytes?: number; parseSVG?: Parameters<typeof vectorArtwork>[1] } = {},
) {
  signal.throwIfAborted();
  const output = await PDFDocument.create();
  const sourceNumbers: number[] = [];
  const copies: PDFPage[] = [];
  // A single pdf-lib copier shares fonts and images across visible originals.
  // Decide visibility while rendering so hidden originals never enter the output.
  const copier = source && PDFObjectCopier.for(source.input.context, output.context);
  const maxBytes = options.maxBytes ?? limit;
  function checkSize(bytes: number) {
    if (bytes > maxBytes) throw Error('This PDF exceeds the ' + (maxBytes >> 20) + ' MiB export limit.');
  }
  let embeddedSize = 0;
  for (const [position, number] of pages.entries()) {
    signal.throwIfAborted();
    const index = number - 1,
      sheet = book.pages[index];
    const art = sheet.scene || sheet.sourcePage === null ? await readArtwork(book, index, signal) : null;
    let page: PDFPage | undefined;
    if (source && copier && sheet.sourcePage !== null && (!sheet.scene || art?.documentVisible)) {
      const original = sheet.sourcePage + 1;
      source.prepare(original);
      const node = copier.copy(source.input.getPage(sheet.sourcePage).node);
      page = output.addPage(PDFPage.of(node, output.context.register(node), output));
      copies.push(page);
      sourceNumbers.push(original);
    }
    if (!page || sheet.scene) {
      if (art) {
        warn(art.warnings);
        if (page) extendSheet(page, art);
        if (
          sheet.sourcePage === null &&
          !sheet.scene &&
          (!sheet.template || sheet.template.toLowerCase() === 'blank')
        ) {
          output.addPage([art.width, art.height]);
          progress(position + 1, pages.length);
          continue;
        }
      }
      if (art && (page || sheet.sourcePage === null || !art.documentVisible)) {
        const form = vectorArtwork(art.svg, options.parseSVG);
        const images = form ? await embedArtworkImages(output, form.images, signal) : null;
        if (form && images) {
          embeddedSize += form.size;
          checkSize(embeddedSize);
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
      const image = await takePNG(result.canvas, signal);
      const bytes = new Uint8Array(await image.arrayBuffer());
      try {
        signal.throwIfAborted();
        embeddedSize += bytes.length;
        checkSize(embeddedSize);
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
  const result = await output.save();
  signal.throwIfAborted();
  checkSize(result.length);
  return new Uint8Array(result.buffer as ArrayBuffer, result.byteOffset, result.byteLength);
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
  const image = await takePNG(background.canvas, signal);
  return new TextEncoder().encode(await withPDFBackground(art.svg, image, signal));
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
    const ext = format === 'original-pdf' ? 'pdf' : format;
    const blob =
      ext === 'pdf' && book
        ? downloadBlob(await book.originalPDF(signal), 'application/pdf')
        : await library.download(doc.id, ext, signal);
    signal.throwIfAborted();
    return { blob, filename: title + '.' + ext, warnings: [] };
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
    (format === 'pdf' || format === 'zip') && pages.some((n) => book.pages[n - 1].sourcePage !== null)
      ? await openSource(await book.originalPDF(signal), signal)
      : undefined;
  try {
    if (format === 'pdf') {
      const bytes = await pdfBytes(book, pages, source, signal, warn, progress);
      const blob = downloadBlob(bytes, 'application/pdf');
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
      let data: Uint8Array<ArrayBuffer> | Blob;
      if (format === 'zip') data = await pdfBytes(book, [number], source, signal, warn, () => {});
      else if (format === 'svg') data = await svgBytes(book, number - 1, signal, warn);
      else {
        const result = await book.render(number - 1, rasterWidth, signal);
        warn(result.warnings);
        data = await takePNG(result.canvas, signal);
      }
      signal.throwIfAborted();
      total += data instanceof Blob ? data.size : data.length;
      if (total > limit) throw Error('This selection exceeds the 256 MiB browser export limit.');
      progress(++done, pages.length);
      return data;
    };
    if (members.length === 1 && format !== 'zip') {
      const data = await render(members[0]);
      const blob = data instanceof Blob ? data : downloadBlob(data, 'image/svg+xml');
      return { blob, filename: members[0].path, warnings: [...messages] };
    }
    const blob = await storedZip(members, async (member) => {
      const data = await render(member);
      return data instanceof Blob ? new Uint8Array(await data.arrayBuffer()) : data;
    });
    return {
      blob: blob.slice(0, blob.size, 'application/zip'),
      filename: title + '-' + suffix + '.zip',
      warnings: [...messages],
    };
  } finally {
    source?.release();
  }
}
