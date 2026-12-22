import { grayscale, PDFArray, PDFDocument, PDFName, PDFNumber, PDFObjectCopier, PDFPage } from 'pdf-lib';
import { copyOptionalContent } from '../export/optionalContent';
import { ensurePageContents, pageRotation, userUnit, visibleBox } from './pdfGeometry';
import type { OutputPage } from './pdfToolsEngine';
import { bindAnnotations, sourceAnnotations } from './pdfToolsLinks';

type Box = ReturnType<PDFPage['getMediaBox']>;

function croppedBox(page: PDFPage, selection: OutputPage) {
  const box = visibleBox(page);
  const rotation = pageRotation(page);
  const sideways = rotation === 90 || rotation === 270;
  const { top, right, bottom, left } = selection.crop ?? { top: 0, right: 0, bottom: 0, left: 0 };
  if (
    ![top, right, bottom, left].every((value) => Number.isFinite(value) && value >= 0) ||
    top + bottom >= 100 ||
    left + right >= 100
  )
    throw new Error('The crop must leave part of the page visible.');

  // Start in the rendered page's coordinates, then rotate its four margins
  // back into PDF space, whose origin is at the lower left.
  const visual = [left / 100, bottom / 100, right / 100, top / 100];
  const shift = rotation / 90;
  const inset = (side: number) => visual[(side + 4 - shift) % 4];
  const x = box.x + box.width * inset(0),
    y = box.y + box.height * inset(1);
  const width = box.width * (1 - inset(0) - inset(2));
  const height = box.height * (1 - inset(1) - inset(3));
  if (![x, y, width, height].every(Number.isFinite) || width <= 0 || height <= 0) {
    throw new Error('Invalid PDF page dimensions.');
  }
  return { x, y, width, height, sideways };
}

function makeNote(output: PDFDocument, original: PDFPage, spec: OutputPage) {
  const box = croppedBox(original, spec);
  const width = box.sideways ? box.height : box.width;
  const height = box.sideways ? box.width : box.height;
  const page = PDFPage.create(output);
  page.setSize(width, height);
  const unit = userUnit(original);
  if (unit !== 1) page.node.set(PDFName.of('UserUnit'), PDFNumber.of(unit));
  if (spec.note === 'lined') {
    const step = Math.max(22 / unit, height / 100);
    const margin = Math.min(24 / unit, width / 10, height / 10);
    const color = grayscale(0.76);
    for (let n = 1; margin + n * step < height - margin; n++) {
      const y = height - margin - n * step;
      page.drawLine({
        start: { x: margin, y },
        end: { x: width - margin, y },
        thickness: 0.45 / unit,
        color,
      });
    }
  }
  return page;
}

type Sources = Map<string, Blob>;

async function compose(sources: Sources, pages: OutputPage[]) {
  if (!pages.length || pages.length > 20000) throw new Error('Choose between 1 and 20,000 output pages.');
  const output = await PDFDocument.create();
  const plan: PDFPage[] = [];
  const bySource = new Map<string, number[]>();
  pages.forEach(({ source }, index) => {
    const group = bySource.get(source);
    if (group) group.push(index);
    else bySource.set(source, [index]);
  });
  for (const [source, indices] of bySource) {
    const file = sources.get(source);
    if (!file) throw new Error('A source PDF is missing.');
    // Read each file in the worker only when its pages are being copied.
    const input = await PDFDocument.load(await file.arrayBuffer(), {
      updateMetadata: false,
    });
    const form = input.catalog.AcroForm();
    if (
      input.catalog.has(PDFName.of('Perms')) ||
      form?.has(PDFName.of('XFA')) ||
      form?.lookupMaybe(PDFName.of('Fields'), PDFArray)?.size()
    ) {
      throw new Error('Use a flattened copy of a signed PDF or editable form.');
    }
    for (const i of indices) {
      const page = pages[i].page;
      if (!Number.isSafeInteger(page) || page < 1 || page > input.getPageCount())
        throw new Error('A source page is missing.');
      if (pages[i].note) plan[i] = makeNote(output, input.getPage(page - 1), pages[i]);
    }
    // Use the same copier for pages and layer defaults so references match.
    const content = indices.filter((i) => !pages[i].note);
    const numbers = content.map((i) => pages[i].page);
    const { annotations, prepare } = sourceAnnotations(input);
    numbers.forEach(prepare);
    await input.flush();
    const copier = PDFObjectCopier.for(input.context, output.context);
    const copies = numbers.map((number) => {
      const node = copier.copy(input.getPage(number - 1).node);
      return PDFPage.of(node, output.context.register(node), output);
    });
    const cropped = new Map<PDFPage, Box>();
    content.forEach((index, j) => {
      const page = copies[j],
        spec = pages[index];
      if (spec.crop && Object.values(spec.crop).some((value) => value !== 0)) {
        const { x, y, width, height } = croppedBox(page, spec);
        cropped.set(page, { x, y, width, height });
        page.setCropBox(x, y, width, height);
        page.setMediaBox(x, y, width, height);
        for (const name of ['BleedBox', 'TrimBox', 'ArtBox']) page.node.delete(PDFName.of(name));
      }
      plan[index] = page;
    });
    const retained = bindAnnotations(output, copies, numbers, annotations, copier, cropped);
    copyOptionalContent(input, output, numbers, copier, retained);
    sources.delete(source);
  }
  for (const page of plan) output.addPage(page);
  ensurePageContents(output);
  return output.save();
}

self.onmessage = async ({ data }: MessageEvent<{ sources: Sources; pages: OutputPage[] }>) => {
  try {
    const bytes = await compose(data.sources, data.pages);
    const buffer =
      bytes.buffer instanceof ArrayBuffer && bytes.byteLength === bytes.buffer.byteLength
        ? bytes.buffer
        : bytes.slice();
    self.postMessage(new Blob([buffer], { type: 'application/pdf' }));
  } catch (error) {
    self.postMessage({ error: error instanceof Error ? error.message : 'Could not assemble the PDF.' });
  }
};
