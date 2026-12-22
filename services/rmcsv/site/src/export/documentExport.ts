import { downloadBlob, fileStem } from '../library/download';
import {
  degrees,
  rgb,
  type StandardFonts,
  type PDFFont,
  PDFArray,
  PDFDict,
  PDFDocument,
  PDFName,
  clip,
  endPath,
  pushGraphicsState,
  rectangle,
  PDFPage,
  PDFObjectCopier,
} from 'pdf-lib';
import { storedZip } from '../library/zip';
import type { Library, LibraryDocument } from '../library/types';
import { ensurePageContents, pageRotation, userUnit, visibleBox } from '../pdf-tools/pdfGeometry';
import { bindAnnotations, sourceAnnotations } from '../pdf-tools/pdfToolsLinks';
import { takePNG, withPDFBackground } from '../render/png';
import { sheetSVG, type PaperLayer } from '../render/artwork';
import type { Artwork, RenderedDocument } from '../render/pages';
import { drawLayer, embedRaster, embedVector, vectorArtwork, type PDFLayer } from './vectorPage';
import { copyOptionalContent } from './optionalContent';
import { shapes } from './shapes';

export type { RenderedDocument } from '../render/pages';
export type ExportFormat = 'pdf' | 'zip' | 'png' | 'svg' | 'rmdoc' | 'original-pdf' | 'epub';
export type ExportResult = { blob: Blob; filename: string; warnings: string[]; requiresAssembly?: boolean };
const limit = 256 << 20;
const rasterWidth = 2560;

// Flattening a pen and a marker together before darkening the source PDF
// paints translucent ink twice. Keep adjacent normal strokes together and
// let the PDF viewer blend markers with the actual background. Retain
// all groups, clip paths and eraser definitions in every pass.
function inkPasses(art: Artwork) {
  const ink = art.ink!;
  const runs: boolean[] = [];
  const marks: { start: number; end: number; run: number }[] = [];
  if (art.typed || art.pattern) runs.push(false);
  let previousColor: string | null = null;
  const root = shapes(ink, true, (node, start, end) => {
    const marker = node.getAttribute('style') === 'mix-blend-mode:darken';
    // Repeated passes of the same marker color accumulate coverage.
    // A different color must see the result of its predecessors.
    const color = marker ? (node.getAttribute('stroke') ?? node.getAttribute('fill')) : null;
    if (runs.at(-1) !== marker || previousColor !== color) runs.push(marker);
    previousColor = color;
    marks.push({ start, end, run: runs.length - 1 });
  });
  // Each run requires a full-size canvas. Bound both raster work and
  // repeated parsing of large assets on heavily interleaved sheets.
  if (!root || !runs.length || runs.length > 6 || runs.length * ink.length > 64 << 20) return;
  return runs.map((darken, index) => ({
    darken,
    overlay() {
      const parts: string[] = [];
      let last = 0;
      for (const { start, end, run } of marks) {
        if (run === index) continue;
        parts.push(ink.slice(last, start));
        last = end;
      }
      parts.push(ink.slice(last));
      return { ink: parts.join(''), includePaper: index === 0 };
    },
  }));
}

// Place a display-oriented transparent overlay in the PDF's unrotated user space.
function overlayPlacement(page: PDFPage, box = visibleBox(page)) {
  const { width, height } = box;
  switch (pageRotation(page)) {
    case 90:
      return { x: box.x + width, y: box.y, width: height, height: width, rotate: degrees(90) };
    case 180:
      return { ...box, x: box.x + width, y: box.y + height, rotate: degrees(180) };
    case 270:
      return { x: box.x, y: box.y + height, width: height, height: width, rotate: degrees(270) };
    default:
      return box;
  }
}

// Keep the original PDF text, images and links when handwriting extends a sheet.
function extendSheet(page: PDFPage, art: Artwork) {
  // pdf-lib appends clips and overlays in place. Shallow copies keep source
  // streams shared without adding every sheet's ink to a shared resource list.
  const contents = page.node.Contents();
  if (contents instanceof PDFArray) page.node.set(PDFName.Contents, contents.clone());
  const resources = page.node.Resources()?.clone();
  if (resources) {
    const objects = resources.lookupMaybe(PDFName.XObject, PDFDict);
    if (objects) resources.set(PDFName.XObject, objects.clone());
    const states = resources.lookupMaybe(PDFName.ExtGState, PDFDict);
    if (states) resources.set(PDFName.ExtGState, states.clone());
    page.node.set(PDFName.Resources, resources);
  }
  const box = visibleBox(page),
    display = overlayPlacement(page, box);
  const unit = userUnit(page);
  const left = art.sourceX / unit,
    top = art.sourceY / unit;
  const right = Math.max(0, art.width / unit - display.width - left);
  const bottom = Math.max(0, art.height / unit - display.height - top);
  if (Math.max(left, top, right, bottom) * unit < 0.01) return;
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

function takePixels(canvas: HTMLCanvasElement) {
  try {
    return canvas.getContext('2d')!.getImageData(0, 0, canvas.width, canvas.height);
  } finally {
    canvas.width = canvas.height = 0;
  }
}

type PDFBook = Pick<RenderedDocument, 'pages' | 'renderArtwork' | 'render' | 'prepareScenes'>;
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
  const unit = userUnit(page);
  return { width: display.width * unit, height: display.height * unit };
}

type SourcePDF = Awaited<ReturnType<typeof openSource>>;
export async function openSource(bytes: Uint8Array, signal: AbortSignal) {
  try {
    signal.throwIfAborted();
    const input = await PDFDocument.load(bytes, { updateMetadata: false });
    await input.flush();
    return { input, ...sourceAnnotations(input), release: () => bytes.fill(0) };
  } catch (error) {
    bytes.fill(0);
    throw error;
  }
}

// PDF supports the original JPEG/PNG bytes. Convert only WebP captures
// instead of flattening every stroke and background on that sheet.
async function webpPNG(url: string, signal: AbortSignal) {
  const image = new Image();
  image.src = url;
  try {
    await image.decode();
    signal.throwIfAborted();
    const canvas = document.createElement('canvas');
    canvas.width = image.naturalWidth;
    canvas.height = image.naturalHeight;
    canvas.getContext('2d')!.drawImage(image, 0, 0);
    const blob = await takePNG(canvas, signal);
    return new Uint8Array(await blob.arrayBuffer());
  } finally {
    image.removeAttribute('src');
  }
}

type Progress = (done: number, total: number) => void;

// Rebuilding the same sheets after a cache miss should not change the file
// just because pdf-lib generated new creation and modification timestamps.
export async function createExportPDF() {
  const output = await PDFDocument.create({ updateMetadata: false });
  output.setProducer('rmcsv (pdf-lib)');
  return output;
}

export async function pdfBytes(
  book: PDFBook,
  pages: number[],
  source: SourcePDF | undefined,
  signal: AbortSignal,
  warn: (messages: string[]) => void,
  progress: Progress,
  options: {
    maxBytes?: number;
    deflate?: (input: string | Uint8Array) => Uint8Array;
    webp?: (url: string, signal: AbortSignal) => Promise<Uint8Array>;
  } = {},
) {
  signal.throwIfAborted();
  const output = await createExportPDF();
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
  const fonts = new Map<StandardFonts, PDFFont>();
  function font(name: StandardFonts) {
    const cached = fonts.get(name);
    if (cached) return cached;
    const face = output.embedStandardFont(name);
    fonts.set(name, face);
    return face;
  }
  async function vector(svg: string) {
    const form = vectorArtwork(svg, font);
    if (!form) return null;
    const layer = await embedVector(output, form, signal, options.webp ?? webpPNG, options.deflate);
    if (layer) {
      embeddedSize += layer.bytes;
      checkSize(embeddedSize);
    }
    return layer;
  }

  function raster(pixels: ImageData): PDFLayer {
    signal.throwIfAborted();
    const layer = embedRaster(output, pixels, options.deflate);
    embeddedSize += layer.bytes;
    checkSize(embeddedSize);
    return layer;
  }

  async function rasterPart(index: number, layer: PaperLayer) {
    const label = layer === 'typed' ? 'Typed notebook text' : 'The labeled paper template';
    warn([label + ' is rasterized in this PDF.']);
    const result = await book.render(index, rasterWidth, signal, { overlayOnly: true, layer });
    warn(result.warnings);
    return raster(takePixels(result.canvas));
  }

  // Keep one paper form per export. Adjacent pages commonly share a complex
  // grid or ruling even though every handwriting overlay is different.
  let paper: { svg: string; layer: PDFLayer } | undefined;
  async function layers(art: Artwork, index: number) {
    if ((!art.pattern && !art.typed) || art.ink === undefined) {
      const layer = await vector(art.svg);
      return layer ? [layer] : null;
    }
    // Preserve the vector ink, including its blend modes, even when text or
    // labels require rasterization. Paint the layers in the native order.
    const ink = art.ink ? await vector(sheetSVG(art, art.ink)) : null;
    if (art.ink && !ink) return null;
    const parts: PDFLayer[] = [];
    if (art.pattern) {
      const svg = sheetSVG(art, art.pattern);
      const background =
        paper?.svg === svg ? paper.layer : ((await vector(svg)) ?? (await rasterPart(index, 'pattern')));
      if (svg.length <= 512 * 1024) paper = { svg, layer: background };
      parts.push(background);
    }
    if (art.typed) parts.push((await vector(sheetSVG(art, art.typed))) ?? (await rasterPart(index, 'typed')));
    if (ink) parts.push(ink);
    return parts;
  }
  for (const [position, number] of pages.entries()) {
    signal.throwIfAborted();
    if (book.prepareScenes && pages.length > 1) await book.prepareScenes(pages, position, signal);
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
        const forms = await layers(art, index);
        if (forms) {
          const target = page ?? output.addPage([art.width, art.height]);
          // A combined notebook SVG already contains the white sheet.
          // Split layers and hidden originals need the same opaque base
          // before the first translucent marker can darken the paper.
          if (!page && (art.pattern || art.typed || sheet.sourcePage !== null))
            target.drawRectangle({ ...target.getSize(), color: rgb(1, 1, 1) });
          const placement = page
            ? overlayPlacement(page)
            : { x: 0, y: 0, width: art.width, height: art.height };
          for (const form of forms) drawLayer(target, form, placement);
          progress(position + 1, pages.length);
          continue;
        }
      }
      warn(['Complex page artwork is rasterized in this PDF.']);
      const blend = !!page && art?.ink?.includes('style="mix-blend-mode:darken"');
      if (blend && page && art) {
        const passes = inkPasses(art);
        if (passes) {
          const placement = overlayPlacement(page);
          for (const pass of passes) {
            const result = await book.render(index, rasterWidth, signal, {
              overlayOnly: true,
              inkPass: pass.overlay(),
            });
            warn(result.warnings);
            drawLayer(page, raster(takePixels(result.canvas)), placement, pass.darken);
          }
          progress(position + 1, pages.length);
          continue;
        }
        warn(['Overlapping translucent marks may differ on this complex PDF page.']);
      }
      const result = await book.render(index, rasterWidth, signal, { overlayOnly: !!page });
      warn(result.warnings);
      const dest = page ?? output.addPage([result.width, result.height]);
      const placement = page
        ? overlayPlacement(page)
        : { x: 0, y: 0, width: result.width, height: result.height };
      // Avoid rasterizing a PDF backdrop. A large scan may be absent from
      // previews, and an opaque copy would also cover selectable vectors.
      // Preserve normal pen colors, then darken only the marker changes.
      const image = takePixels(result.canvas);
      if (blend) {
        const base = await book.render(index, rasterWidth, signal, { overlayOnly: true, omitMarkers: true });
        warn(base.warnings);
        const normal = takePixels(base.canvas);
        if (normal.width !== image.width || normal.height !== image.height)
          throw Error('Inconsistent overlay dimensions.');
        // Do not apply translucent pen edges twice.
        const a = new Uint32Array(normal.data.buffer, normal.data.byteOffset, normal.width * normal.height);
        const b = new Uint32Array(image.data.buffer, image.data.byteOffset, image.width * image.height);
        for (let i = 0; i < b.length; i++) if (a[i] === b[i]) b[i] = 0;
        drawLayer(dest, raster(normal), placement);
      }
      drawLayer(dest, raster(image), placement, blend);
    }
    progress(position + 1, pages.length);
  }
  if (source && copier) {
    const retained = bindAnnotations(output, copies, sourceNumbers, source.annotations, copier);
    copyOptionalContent(source.input, output, sourceNumbers, copier, retained);
  }
  signal.throwIfAborted();
  ensurePageContents(output);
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
      // Preserve the PDF Tools copy and validation step for forms and signatures.
      const requiresAssembly =
        !!source?.input.catalog.has(PDFName.of('Perms')) ||
        !!source?.input.catalog.has(PDFName.of('AcroForm'));
      return { blob, filename: title + '.pdf', warnings: [...messages], requiresAssembly };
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
      await book.prepareScenes?.(pages, done, signal);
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
