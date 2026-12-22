// Exercise the real exporter and PDF Tools worker in one process, without a browser.
import assert from 'node:assert/strict';
import { after, test } from 'node:test';
import { createCanvas } from '@napi-rs/canvas';
import { degrees, PDFDict, PDFDocument, PDFName, PDFString } from 'pdf-lib';
import { getDocument } from 'pdfjs-dist/legacy/build/pdf.mjs';
// Let PDF.js initialize its global shims before installing the in-process worker.
import 'pdfjs-dist/legacy/build/pdf.worker.mjs';
import { createServer } from 'vite';
import type { Library } from '../src/library/types';
import type { Page, SourceGroup } from '../src/pdf-tools/editorModel';
import type { Notebook } from '../src/pdf-tools/sources';

const vite = await createServer({
  configFile: false,
  server: { middlewareMode: true, watch: null, ws: false },
  optimizeDeps: { noDiscovery: true },
  plugins: [
    {
      name: 'no-local-preview',
      enforce: 'pre',
      resolveId: (id) => (id === '../render/pdfData' ? '\0preview' : undefined),
      load: (id) =>
        id === '\0preview'
          ? 'export function openPDFData() { throw Error("Unexpected preview"); }'
          : undefined,
    },
  ],
});
const worker = {} as { onmessage(event: { data: unknown }): Promise<void>; postMessage(data: unknown): void };
let copies = 0;
const globals = {
  self: worker,
  Worker: class {
    onmessage!: (event: { data: unknown }) => void;
    postMessage(data: unknown) {
      copies++;
      worker.postMessage = (result) => this.onmessage({ data: result });
      void worker.onmessage({ data: structuredClone(data) });
    }
    terminate() {}
  },
};
for (const [name, value] of Object.entries(globals)) {
  const previous = Object.getOwnPropertyDescriptor(globalThis, name);
  Object.defineProperty(globalThis, name, { configurable: true, value });
  after(() => {
    if (previous) Object.defineProperty(globalThis, name, previous);
    else Reflect.deleteProperty(globalThis, name);
  });
}
after(() => vite.close());
await vite.ssrLoadModule('/src/pdf-tools/pdfTools.worker.ts');
const { assemblePDF } = (await vite.ssrLoadModule(
  '/src/pdf-tools/assemblePDF.ts',
)) as typeof import('../src/pdf-tools/assemblePDF');

const marker = PDFName.of('TestOmitted');
async function notebook(links = false) {
  const doc = await PDFDocument.create();
  const text = doc.addPage([200, 110]);
  text.setRotation(degrees(90));
  text.setCropBox(5, 10, 160, 70);
  text.node.set(PDFName.of('UserUnit'), doc.context.obj(2));
  text.drawText('Included', { x: 30, y: 30, size: 12 });
  const omitted = doc.addPage();
  omitted.node.set(marker, PDFString.of('omitted page'));
  const scan = doc.addPage([120, 80]);
  const image = createCanvas(120, 80);
  image.getContext('2d').fillStyle = '#00ff00';
  image.getContext('2d').fillRect(0, 0, 120, 80);
  scan.drawImage(await doc.embedPng(image.toBuffer('image/png')));
  scan.node.addAnnot(
    doc.context.register(
      doc.context.obj({
        Type: 'Annot',
        Subtype: 'Text',
        Rect: [70, 10, 90, 30],
        Contents: PDFString.of('Included comment'),
      }),
    ),
  );
  if (links) {
    for (const target of [text, omitted]) {
      const link = doc.context.obj({
        Type: 'Annot',
        Subtype: 'Link',
        Rect: [20, 20, 40, 40],
        Dest: [target.ref, 'Fit'],
      });
      if (target === omitted) link.set(marker, PDFString.of('omitted annotation'));
      scan.node.addAnnot(doc.context.register(link));
    }
  }
  const bytes = await doc.save();
  const pages = [0, 1, 2].map((sourcePage) => ({ sourcePage, scene: sourcePage === 2 ? 'ink.rm' : null }));
  return {
    name: 'Synthetic',
    entry: { title: 'Synthetic' },
    pages,
    book: {
      pages,
      originalPDF: async () => Uint8Array.from(bytes),
      renderArtwork: async () => ({
        width: 120,
        height: 80,
        sourceX: 0,
        sourceY: 0,
        documentVisible: true,
        warnings: [],
        svg: '<svg viewBox="0 0 120 80"><rect x="4" y="4" width="8" height="8" fill="#ff0000"/></svg>',
      }),
    },
  } as unknown as Notebook;
}
function pages(): Page[] {
  return [3, 1].map((page) => ({ source: 'doc', key: page, page }));
}
function assemble(doc: Notebook, output: Page[], signal = new AbortController().signal) {
  const group: SourceGroup = { id: 'doc', source: { doc, name: doc.name }, pages: output };
  return assemblePDF(output, [group], {} as Library, () => {}, signal);
}

async function inspect(blob: Blob) {
  const doc = await PDFDocument.load(await blob.arrayBuffer());
  for (const [, object] of doc.context.enumerateIndirectObjects())
    if (object instanceof PDFDict) assert.equal(object.has(marker), false, 'omitted object survived');
  const task = getDocument({
    data: new Uint8Array(await blob.arrayBuffer()),
    useSystemFonts: false,
    verbosity: 0,
  });
  try {
    const pdf = await task.promise;
    assert.equal(pdf.numPages, 2);
    const scan = await pdf.getPage(1),
      text = await pdf.getPage(2);
    const canvas = createCanvas(120, 80);
    await scan.render({
      canvas: canvas as unknown as HTMLCanvasElement,
      viewport: scan.getViewport({ scale: 1 }),
    }).promise;
    const ctx = canvas.getContext('2d');
    assert.deepEqual([...ctx.getImageData(8, 8, 1, 1).data], [255, 0, 0, 255]);
    assert.deepEqual([...ctx.getImageData(40, 8, 1, 1).data], [0, 255, 0, 255]);
    const comments = await scan.getAnnotations();
    assert.equal(comments[0].contentsObj.str, 'Included comment');
    assert.deepEqual([text.rotate, text.userUnit, text.view], [90, 2, [5, 10, 165, 80]]);
    const content = await text.getTextContent();
    assert.equal(content.items.map((item) => ('str' in item ? item.str : '')).join(''), 'Included');
    if (comments.length > 1) assert.equal(comments[1].dest[0].num, text.ref!.num);
    return comments.length;
  } finally {
    await task.destroy();
  }
}

test('one reordered notebook keeps the scan, overlay, comment, text and page geometry in one pass', async () => {
  const doc = await notebook(),
    output = pages(),
    before = copies;
  const result = await assemble(doc, output);
  assert.equal(result.pages, output);
  assert.equal(copies, before);
  assert.equal(await inspect(result.blob), 1);
  // Zero margins exercise the worker path without altering any page geometry.
  const edited = pages();
  edited[0].crop = { left: 0, top: 0, right: 0, bottom: 0 };
  assert.equal(await inspect((await assemble(doc, edited)).blob), 1);
  assert.equal(copies, before + 1);
});

test('internal links retain their reordered destinations and discard omitted annotation objects', async () => {
  const before = copies;
  const result = await assemble(await notebook(true), pages());
  assert.equal(copies, before);
  assert.equal(await inspect(result.blob), 2);
});

test('repeated pages and form-backed notebooks keep the assembly step', async () => {
  const doc = await notebook();
  const before = copies;
  const output = pages();
  output.push({ ...output[1], key: 4 });
  const repeated = await assemble(doc, output);
  assert.equal(copies, before + 1);
  assert.equal((await PDFDocument.load(await repeated.blob.arrayBuffer())).getPageCount(), 3);

  const source = await PDFDocument.load(await doc.book.originalPDF(new AbortController().signal));
  source.catalog.set(PDFName.of('AcroForm'), source.context.obj({ Fields: [] }));
  const bytes = await source.save();
  doc.book.originalPDF = async () => Uint8Array.from(bytes);
  await assemble(doc, pages());
  assert.equal(copies, before + 2);
});

test('warnings survive assembly and cancellation during rendering delivers no output', async () => {
  const doc = await notebook(),
    render = doc.book.renderArtwork;
  doc.book.renderArtwork = async (...args) => ({ ...(await render(...args)), warnings: ['Page warning'] });
  assert.deepEqual((await assemble(doc, pages())).warnings, ['Page warning']);
  const before = copies,
    controller = new AbortController();
  doc.book.renderArtwork = async (index, signal) => {
    assert.equal(signal, controller.signal);
    controller.abort();
    return render(index, signal);
  };
  await assert.rejects(assemble(doc, pages(), controller.signal), { name: 'AbortError' });
  assert.equal(copies, before);
});

test('a single local file still rejects signed documents and editable forms', async () => {
  for (const field of ['Perms', 'AcroForm']) {
    const doc = await PDFDocument.create();
    doc.addPage();
    doc.catalog.set(PDFName.of(field), doc.context.obj({ Fields: [{ FT: 'Tx' }] }));
    const file = new File([Uint8Array.from(await doc.save())], 'input.pdf');
    const output = [{ key: 1, page: 1, source: 'local' }];
    const group: SourceGroup = {
      id: 'local',
      pages: output,
      source: {
        name: file.name,
        file,
        pdf: { count: 1, thumbnail: async () => assert.fail(), dispose() {} },
      },
    };
    await assert.rejects(
      assemblePDF(output, [group], {} as Library, () => {}, new AbortController().signal),
      /flattened copy/,
    );
  }
});
