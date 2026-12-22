// Exercise the PDF Tools worker's message boundary without a browser or network.
import assert from 'node:assert/strict';
import { after, test } from 'node:test';
import { createCanvas } from '@napi-rs/canvas';
import { PDFArray, PDFDict, PDFDocument, PDFName, PDFString } from 'pdf-lib';
import { getDocument } from 'pdfjs-dist/legacy/build/pdf.mjs';
import { createServer } from 'vite';
import type { OutputPage } from '../src/pdf-tools/pdfToolsEngine';

const vite = await createServer({
  configFile: false,
  server: { middlewareMode: true, watch: null, ws: false },
  optimizeDeps: { noDiscovery: true },
});
after(() => vite.close());
type Job = { sources: Map<string, Blob>; pages: OutputPage[] };
const worker = {} as {
  onmessage(message: { data: Job }): Promise<void>;
  postMessage(result: Blob | { error: string }): void;
};
async function assemble(files: Record<string, Uint8Array>, pages: OutputPage[]) {
  const sources = new Map(Object.entries(files).map(([id, data]) => [id, new Blob([Uint8Array.from(data)])]));
  const previous = Object.getOwnPropertyDescriptor(globalThis, 'self');
  Object.assign(globalThis, { self: worker });
  try {
    await vite.ssrLoadModule('/src/pdf-tools/pdfTools.worker.ts');
    let blob: Blob | undefined;
    worker.postMessage = (result) => {
      if ('error' in result) throw Error(result.error);
      blob = result;
    };
    await worker.onmessage({ data: { sources, pages } });
    assert(blob);
    return new Uint8Array(await blob.arrayBuffer());
  } finally {
    if (previous) Object.defineProperty(globalThis, 'self', previous);
    else Reflect.deleteProperty(globalThis, 'self');
  }
}

const name = PDFName.of;
async function layered(base: 'ON' | 'OFF') {
  const doc = await PDFDocument.create();
  const c = doc.context;
  const group = (title: string) => c.register(c.obj({ Type: 'OCG', Name: PDFString.of(title) }));
  const shown = group('Shown'),
    hidden = group('Hidden'),
    markup = group('Annotation only'),
    omitted = group('Omitted');
  const page = doc.addPage([200, 100]);
  const target = doc.addPage([200, 100]);
  target.drawText('Destination ' + base, { x: 20, y: 40, size: 12 });
  doc.addPage([200, 100]).node.set(PDFName.Resources, c.obj({ Properties: { Other: omitted } }));
  page.node.set(PDFName.Resources, c.obj({ Properties: { Shown: shown, Hidden: hidden } }));
  page.node.set(
    PDFName.Contents,
    c.register(
      c.stream(
        '/OC /Shown BDC 1 0 0 rg 0 0 200 100 re f EMC\n' + '/OC /Hidden BDC 0 0 1 rg 0 0 200 100 re f EMC',
      ),
    ),
  );
  page.node.addAnnot(
    c.register(c.obj({ Type: 'Annot', Subtype: 'Link', Rect: [50, 10, 90, 30], Dest: [target.ref, 'Fit'] })),
  );
  const appearance = c.register(
    c.stream('0 1 0 rg 0 0 20 20 re f', { Type: 'XObject', Subtype: 'Form', BBox: [0, 0, 20, 20] }),
  );
  page.node.addAnnot(
    c.register(
      c.obj({ Type: 'Annot', Subtype: 'Square', Rect: [10, 10, 30, 30], OC: markup, AP: { N: appearance } }),
    ),
  );
  doc.catalog.set(
    name('OCProperties'),
    c.obj({
      OCGs: [shown, hidden, markup, omitted],
      D: {
        BaseState: base,
        ...(base === 'OFF' ? { ON: [shown, markup] } : { OFF: [hidden] }),
        Locked: [hidden, omitted],
        AS: [{ Event: 'View', Category: ['View'] }],
      },
    }),
  );
  return doc.save();
}

test('merging layered sources preserves each default, selected groups, internal links and text', async () => {
  const sources = { a: await layered('ON'), b: await layered('OFF') };
  const bytes = await assemble(sources, [
    { source: 'a', page: 1 },
    { source: 'b', page: 1 },
    { source: 'b', page: 2 },
    { source: 'a', page: 2 },
    { source: 'b', page: 1 },
  ]);
  const output = await PDFDocument.load(bytes);
  const layers = output.catalog.lookup(name('OCProperties'), PDFDict);
  assert.equal(layers.lookup(name('OCGs'), PDFArray).size(), 6);
  const defaults = layers.lookup(name('D'), PDFDict);
  assert.equal(defaults.lookup(name('OFF'), PDFArray).size(), 2);
  assert.equal(defaults.lookup(name('Locked'), PDFArray).size(), 2);
  const rules = defaults.lookup(name('AS'), PDFArray);
  assert.equal(rules.size(), 2);
  for (const rule of rules.asArray())
    assert.equal((rule as PDFDict).lookup(name('OCGs'), PDFArray).size(), 3);
  const task = getDocument({ data: bytes, useSystemFonts: false, verbosity: 0 });
  try {
    const pdf = await task.promise;
    for (const [index, dest, label] of [
      [1, 4, 'ON'],
      [2, 3, 'OFF'],
      [5, 3, 'OFF'],
    ] as const) {
      const page = await pdf.getPage(index);
      const canvas = createCanvas(200, 100);
      await page.render({
        canvas: canvas as unknown as HTMLCanvasElement,
        viewport: page.getViewport({ scale: 1 }),
      }).promise;
      assert.deepEqual([...canvas.getContext('2d').getImageData(10, 10, 1, 1).data], [255, 0, 0, 255]);
      assert.deepEqual([...canvas.getContext('2d').getImageData(20, 80, 1, 1).data], [0, 255, 0, 255]);
      const [link] = await page.getAnnotations();
      const target = await pdf.getPage(dest);
      assert.equal(link.dest[0].num, target.ref!.num);
      const text = await target.getTextContent();
      assert.equal(
        text.items.map((item) => ('str' in item ? item.str : '')).join(''),
        'Destination ' + label,
      );
    }
  } finally {
    await task.destroy();
  }
});

test('an omitted destination leaves no link, appearance stream or layer, even on duplicate sheets', async () => {
  const doc = await PDFDocument.create();
  const source = doc.addPage();
  const target = doc.addPage();
  const c = doc.context;
  const group = c.register(c.obj({ Type: 'OCG', Name: PDFString.of('Link appearance') }));
  doc.catalog.set(name('OCProperties'), c.obj({ OCGs: [group], D: { OFF: [group] } }));
  const appearance = c.register(
    c.stream('1 0 0 rg 0 0 10 10 re f', { Type: 'XObject', Subtype: 'Form', BBox: [0, 0, 10, 10] }),
  );
  const link = c.obj({
    Type: 'Annot',
    Subtype: 'Link',
    P: source.ref,
    Rect: [0, 0, 10, 10],
    A: { S: 'GoTo', D: [target.ref, 'Fit'] },
    OC: group,
    AP: { N: appearance },
    Contents: PDFString.of('Omitted destination'),
  });
  source.node.addAnnot(c.register(link));
  source.node.addAnnot(c.register(c.obj({ Type: 'Annot', Subtype: 'Square', Rect: [0, 0, 20, 20] })));
  const files = { a: await doc.save() };
  const first = { source: 'a', page: 1 };
  const partial = await PDFDocument.load(await assemble(files, [first, first]));
  for (const page of partial.getPages()) {
    const annotations = page.node.Annots()!;
    assert.equal(annotations.size(), 1);
    assert.equal(annotations.lookup(0, PDFDict).lookup(name('Subtype')), name('Square'));
  }
  assert(!partial.catalog.has(name('OCProperties')));
  for (const [, object] of partial.context.enumerateIndirectObjects()) {
    if (object instanceof PDFDict) assert.notEqual(object.lookup(name('Subtype')), name('Link'));
    if ('dict' in object && object.dict instanceof PDFDict)
      assert.notEqual(object.dict.lookup(name('Subtype')), name('Form'));
  }
  const complete = await PDFDocument.load(await assemble(files, [first, { source: 'a', page: 2 }, first]));
  const [left, dest, right] = complete.getPages();
  const layers = complete.catalog.lookup(name('OCProperties'), PDFDict);
  const hidden = layers.lookup(name('D'), PDFDict).lookup(name('OFF'), PDFArray);
  for (const page of [left, right]) {
    const annotations = page.node.Annots()!;
    assert.equal(annotations.size(), 2);
    const link = annotations.lookup(0, PDFDict);
    assert.equal(link.get(name('P')), page.ref);
    assert.equal(link.get(name('OC')), hidden.get(0));
    assert(link.has(name('AP')));
    assert.equal(link.lookup(name('A'), PDFDict).lookup(name('D'), PDFArray).get(0), dest.ref);
  }
});

test('cropping and notes use the displayed boxes, rotation and units even for reversed corners', async () => {
  const doc = await PDFDocument.create();
  const page = doc.addPage([200, 100]);
  page.node.set(PDFName.MediaBox, doc.context.obj([200, 100, 0, 0]));
  page.node.set(PDFName.CropBox, doc.context.obj([160, 90, 40, 10]));
  page.node.set(PDFName.Rotate, doc.context.obj(-90));
  page.node.set(name('UserUnit'), doc.context.obj(2));
  const spec = { source: 'doc', page: 1, crop: { left: 25, top: 10, right: 0, bottom: 10 } };
  const bytes = await assemble({ doc: await doc.save() }, [
    spec,
    { ...spec, note: 'blank' },
    { ...spec, note: 'lined' },
  ]);
  const output = await PDFDocument.load(bytes);
  assert.deepEqual(output.getPage(0).getCropBox(), { x: 52, y: 10, width: 96, height: 60 });
  for (const sheet of output.getPages()) assert(sheet.node.Contents());
  const task = getDocument({ data: bytes, verbosity: 0 });
  try {
    const pdf = await task.promise;
    for (const number of [1, 2, 3]) {
      const { width, height } = (await pdf.getPage(number)).getViewport({ scale: 1 });
      assert.deepEqual([width, height], [120, 192]);
    }
  } finally {
    await task.destroy();
  }
});
