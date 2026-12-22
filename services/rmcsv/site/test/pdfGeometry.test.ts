// Run from site/ with node --experimental-strip-types --test test/pdfGeometry.test.ts
import assert from 'node:assert/strict';
import { after, test } from 'node:test';
import { createCanvas } from '@napi-rs/canvas';
import { PDFDict, PDFDocument, PDFName, PDFStream, rgb } from 'pdf-lib';
import { getDocument, OPS, type PDFDocumentProxy, type PDFPageProxy } from 'pdfjs-dist/legacy/build/pdf.mjs';
import { createServer } from 'vite';

const vite = await createServer({
  configFile: false,
  server: { middlewareMode: true, watch: null, ws: false },
  optimizeDeps: { noDiscovery: true },
});
after(() => vite.close());
const { openSource, pdfBytes, sourceDimensions } = (await vite.ssrLoadModule(
  '/src/export/documentExport.ts',
)) as typeof import('../src/export/documentExport');
const signal = new AbortController().signal;

test('marker conversion reads blend and opacity without applying CSS or creating a browser document', async () => {
  const { vectorArtwork } = (await vite.ssrLoadModule(
    '/src/export/vectorPage.ts',
  )) as typeof import('../src/export/vectorPage');
  const render = (style: string) =>
    vectorArtwork(
      '<svg viewBox="0 0 100 100"><rect width="90" height="24" x="1" y="3" fill="#fefd60" ' +
        'opacity="0.75" style="' +
        style +
        '"/></svg>',
    );
  const form = render('mix-blend-mode:darken');
  assert(form);
  assert.deepEqual([...form.opacity.values()], [{ CA: 0.75, ca: 0.75, BM: 'Darken' }]);
  assert.match(form.stream, /\/G0 gs/);
  assert.equal(render('mix-blend-mode:screen'), null);
  assert.equal(render('mix-blend-mode:darken" opacity="0.25'), null);
});

async function inspect(bytes: Uint8Array, read: (pdf: PDFDocumentProxy) => Promise<void>) {
  const task = getDocument({
    data: Uint8Array.from(bytes),
    useSystemFonts: false,
    useWorkerFetch: false,
    useWasm: false,
    verbosity: 0,
  });
  try {
    await read(await task.promise);
  } finally {
    await task.destroy();
  }
}

test('PDF dimensions agree with PDF.js for page box, rotation and unit variants', async () => {
  const doc = await PDFDocument.create();
  const boxes = [
    { media: [-80, -50, 140, 90], crop: [-100, -20, 80, 125], angle: 90, unit: 2 },
    { media: [-80, -50, 140, 90], crop: [-10, 5, 80, 60], angle: 180, unit: 0.75 },
    { media: [-80, -50, 140, 90], crop: [200, 150, 290, 170], angle: 270, unit: 1 },
    { media: [-80, -50, 140, 90], crop: [80, 60, -10, 5], angle: -90, unit: 1.25 },
    { media: [140, -50, -80, 90], crop: [-10, 60, 80, 5], angle: 450, unit: 2 },
    { media: [100, 90, -100, -80], crop: [180, 60, -110, -55], angle: 0, unit: 1 },
    { media: [0, 0, 100, 50], crop: [0, 0, 100, 50], angle: 0, unit: 0 },
    { media: [0, 0, 100, 50], crop: [0, 0, 100, 50], angle: 45, unit: -2 },
    { media: [0, 0, 100, 50], crop: [0, 0, 90], angle: 0, unit: 'Invalid' },
    { media: [0, 0, 0, 50], crop: [0, 0, 0, 50], angle: 0, unit: 1 },
  ];
  for (const { media, crop, angle, unit } of boxes) {
    const page = doc.addPage();
    page.node.set(PDFName.MediaBox, doc.context.obj(media));
    page.node.set(PDFName.CropBox, doc.context.obj(crop));
    page.node.set(PDFName.Rotate, doc.context.obj(angle));
    page.node.set(
      PDFName.of('UserUnit'),
      typeof unit === 'string' ? PDFName.of(unit) : doc.context.obj(unit),
    );
  }
  await inspect(await doc.save(), async (pdf) => {
    for (const [i, page] of doc.getPages().entries()) {
      const { width, height } = (await pdf.getPage(i + 1)).getViewport({ scale: 1 });
      assert.deepEqual(sourceDimensions(page), { width, height }, JSON.stringify(boxes[i]));
    }
  });
});

type Sheet = { sourcePage: number; width: number; height: number; left: number; top: number };
async function exportSheets(doc: PDFDocument, sheets: Sheet[]) {
  const source = await openSource(await doc.save(), signal);
  try {
    return await pdfBytes(
      {
        pages: sheets.map(({ sourcePage }, index) => ({
          id: String(index),
          sourcePage,
          scene: index + '.rm',
          template: '',
          thumbnail: null,
        })),
        async renderArtwork(index) {
          const { width, height, left: sourceX, top: sourceY } = sheets[index];
          const svg =
            `<svg viewBox="0 0 ${width} ${height}">` +
            `<rect x="${3 + index * 9}" y="3" width="6" height="6" fill="#ff0000"/>` +
            `<rect x="${width - 10}" y="${height - 10}" width="6" height="6" fill="#ff00ff"/></svg>`;
          return { width, height, sourceX, sourceY, documentVisible: true, warnings: [], svg };
        },
        async render() {
          return assert.fail('Unexpected raster fallback');
        },
      },
      sheets.map((_, i) => i + 1),
      source,
      signal,
      (warnings) => assert.deepEqual(warnings, []),
      () => {},
    );
  } finally {
    source.release();
  }
}

async function colors(page: PDFPageProxy) {
  const viewport = page.getViewport({ scale: 1 });
  const canvas = createCanvas(viewport.width, viewport.height);
  await page.render({ canvas: canvas as unknown as HTMLCanvasElement, viewport }).promise;
  return (x: number, y: number) =>
    Array.from(canvas.getContext('2d').getImageData(x, y, 1, 1).data.slice(0, 3));
}

test('shared form widgets and comment threads stay on the selected copy of a sheet', async () => {
  const doc = await PDFDocument.create();
  const selected = doc.addPage([200, 100]);
  const omitted = doc.addPage([200, 100]);
  const c = doc.context,
    name = PDFName.of;
  const field = doc.getForm().createTextField('Project');
  field.setText('Ink');
  for (const page of [selected, omitted])
    field.addToPage(page, { x: 20, y: 20, width: 100, height: 40, backgroundColor: rgb(0, 1, 0) });
  const png = createCanvas(10, 10).toBuffer('image/png');
  omitted.drawImage(await doc.embedPng(png));
  const add = (value: PDFDict) => {
    const ref = c.register(value);
    selected.node.addAnnot(ref);
    return ref;
  };
  const attrs = { Type: 'Annot', Subtype: 'Text', Rect: [130, 10, 150, 30], P: selected.ref };
  const comment = c.obj(attrs);
  const ref = add(comment);
  comment.set(name('Popup'), add(c.obj({ ...attrs, Subtype: 'Popup', Parent: ref })));
  add(c.obj({ ...attrs, Rect: [155, 10, 175, 30], IRT: ref }));
  const sheet = { sourcePage: 0, width: 200, height: 100, left: 0, top: 0 };
  const bytes = await exportSheets(doc, [sheet, sheet]);
  const result = await PDFDocument.load(bytes);
  let leaves = 0;
  for (const [, entry] of result.context.enumerateIndirectObjects()) {
    if (entry instanceof PDFDict && entry.lookup(name('Type')) === name('Page')) leaves++;
    if (entry instanceof PDFStream) assert.notEqual(entry.dict.lookup(name('Subtype')), name('Image'));
  }
  assert.equal(leaves, 2);
  for (const page of result.getPages()) {
    const annotations = page.node.Annots()!;
    assert.equal(annotations.size(), 4);
    for (let i = 0; i < 4; i++) assert.equal(annotations.lookup(i, PDFDict).get(name('P')), page.ref);
    const widget = annotations.lookup(0, PDFDict);
    assert(!widget.has(name('Parent')));
    assert.equal(widget.lookup(name('FT')), name('Tx'));
    assert.equal(annotations.lookup(1, PDFDict).get(name('Popup')), annotations.get(2));
    assert.equal(annotations.lookup(2, PDFDict).get(name('Parent')), annotations.get(1));
    assert.equal(annotations.lookup(3, PDFDict).get(name('IRT')), annotations.get(1));
  }
  await inspect(bytes, async (pdf) => {
    for (const i of [1, 2]) {
      const page = await pdf.getPage(i);
      const widget = (await page.getAnnotations()).find((item) => item.subtype === 'Widget');
      assert.equal(widget?.fieldValue, 'Ink');
      const sample = await colors(page);
      assert.deepEqual(sample(112, 60), [0, 255, 0]);
    }
  });
});

test('extending a rotated sheet preserves vector ink, clipping, source positions and internal links', async () => {
  const doc = await PDFDocument.create();
  const pages = [0, 90, 180, 270].map((rotation) => {
    const page = doc.addPage();
    page.setMediaBox(-80, -50, 220, 140);
    page.setCropBox(-100, -20, 180, 145);
    if (rotation === 180) page.node.set(PDFName.MediaBox, doc.context.obj([140, -50, -80, 90]));
    if (rotation === 270) page.node.set(PDFName.CropBox, doc.context.obj([80, 125, -100, -20]));
    page.node.set(PDFName.Rotate, doc.context.obj(rotation));
    page.node.set(PDFName.of('UserUnit'), doc.context.obj(2));
    // Overpaint the crop on all sides. No green may bleed into new paper.
    page.drawRectangle({ x: -200, y: -200, width: 400, height: 400, color: rgb(0, 1, 0) });
    page.drawRectangle({ x: -44, y: 36, width: 8, height: 8, color: rgb(0, 0, 1) });
    return page;
  });
  for (const [i, page] of pages.entries()) {
    page.node.addAnnot(
      doc.context.register(
        doc.context.obj({
          Type: 'Annot',
          Subtype: 'Link',
          Rect: [-44, 36, -36, 44],
          Border: [0, 0, 0],
          Dest: [pages[(i + 1) % 4].ref, 'XYZ', -40, 40, null],
        }),
      ),
    );
  }
  const sheets = pages.map((_, sourcePage) => ({
    sourcePage,
    width: (sourcePage % 2 ? 220 : 320) + 36,
    height: (sourcePage % 2 ? 320 : 220) + 46,
    left: 13,
    top: 17,
  }));
  const centers: number[][] = [];
  await inspect(await doc.save(), async (pdf) => {
    for (let i = 1; i <= pdf.numPages; i++) {
      centers.push((await pdf.getPage(i)).getViewport({ scale: 1 }).convertToViewportPoint(-40, 40));
    }
  });
  await inspect(await exportSheets(doc, sheets), async (pdf) => {
    for (const [i, { width, height, left, top }] of sheets.entries()) {
      const page = await pdf.getPage(i + 1);
      const view = page.getViewport({ scale: 1 });
      assert.deepEqual([view.width, view.height], [width, height]);
      const [x, y] = centers[i];
      assert.deepEqual(view.convertToViewportPoint(-40, 40), [x + left, y + top]);
      const [link] = await page.getAnnotations();
      assert.deepEqual(link.rect, [-44, 36, -36, 44]);
      assert.equal(link.dest[0].num, (await pdf.getPage(((i + 1) % 4) + 1)).ref!.num);
      const ops = await page.getOperatorList();
      assert(ops.fnArray.includes(OPS.paintFormXObjectBegin));
      assert(!ops.fnArray.includes(OPS.paintImageXObject));
      const pixel = await colors(page);
      assert.deepEqual(pixel(x + left, y + top), [0, 0, 255]);
      assert.deepEqual(pixel(left + 3, top + 3), [0, 255, 0]);
      assert.deepEqual(pixel(6 + i * 9, 6), [255, 0, 0]);
      assert.deepEqual(pixel(width - 7, height - 7), [255, 0, 255]);
      for (const [px, py] of [
        [6, height / 2],
        [width / 2, 8],
        [width - 6, height / 2],
        [width / 2, height - 8],
      ])
        assert.deepEqual(pixel(px, py), [255, 255, 255]);
    }
  });
});

test('a large UserUnit does not hide small extensions in physical points', async () => {
  const doc = await PDFDocument.create();
  const page = doc.addPage([0.01, 0.02]);
  page.node.set(PDFName.of('UserUnit'), doc.context.obj(10000));
  await inspect(
    await exportSheets(doc, [{ sourcePage: 0, width: 136, height: 246, left: 13, top: 17 }]),
    async (pdf) => {
      const view = (await pdf.getPage(1)).getViewport({ scale: 1 });
      assert(Math.abs(view.width - 136) < 1e-6 && Math.abs(view.height - 246) < 1e-6);
    },
  );
});

test('two notebook sheets using one PDF background keep independent ink', async () => {
  const doc = await PDFDocument.create();
  doc.addPage([100, 100]).drawRectangle({ x: 0, y: 0, width: 100, height: 100, color: rgb(1, 1, 1) });
  const sheet = { sourcePage: 0, width: 100, height: 100, left: 0, top: 0 };
  await inspect(await exportSheets(doc, [sheet, sheet]), async (pdf) => {
    for (const i of [0, 1]) {
      const pixel = await colors(await pdf.getPage(i + 1));
      assert.deepEqual(pixel(6 + i * 9, 6), [255, 0, 0]);
      assert.deepEqual(pixel(6 + (1 - i) * 9, 6), [255, 255, 255]);
    }
  });
});

test('shared source resources keep one background and only the current sheet’s ink', async () => {
  const doc = await PDFDocument.create();
  const { context } = doc;
  const background = context.register(
    context.stream('0 1 0 rg 0 0 100 100 re f', { Type: 'XObject', Subtype: 'Form', BBox: [0, 0, 100, 100] }),
  );
  const objects = context.register(context.obj({ Paper: background }));
  const resources = context.register(context.obj({ XObject: objects }));
  const contents = context.register(context.stream('/Paper Do'));
  const sheets = Array.from({ length: 4 }, (_, sourcePage) => {
    const { node } = doc.addPage([100, 100]);
    // The first two pages share the whole dictionary. The others share only its XObjects.
    node.set(PDFName.Resources, sourcePage < 2 ? resources : context.obj({ XObject: objects }));
    node.set(PDFName.Contents, contents);
    return { sourcePage, width: 100, height: 100, left: 0, top: 0 };
  });
  const output = await PDFDocument.load(await exportSheets(doc, sheets));
  const papers = output.getPages().map((page) => {
    const xobjects = page.node.Resources()!.lookup(PDFName.XObject, PDFDict);
    assert.equal(xobjects.keys().length, 2);
    return xobjects.lookup(PDFName.of('Paper'), PDFStream);
  });
  assert.equal(new Set(papers).size, 1);
});

test('repeated ruling uses one form and the byte limit applies to compressed PDF data', async () => {
  const pages = Array.from({ length: 6 }, (_, index) => ({
    id: String(index),
    sourcePage: null,
    scene: index + '.rm',
    template: 'Custom',
    thumbnail: null,
  }));
  const { sheetSVG, pointsPerUnit } = await vite.ssrLoadModule('/src/render/artwork.ts');
  const pattern =
    '<path d="' +
    'M 0 38 L 320 38 '.repeat(1800).trim() +
    '" fill="none" stroke="#808080" stroke-width="8" stroke-dasharray="16 16"/>';
  const build = (maxBytes: number) =>
    pdfBytes(
      {
        pages,
        async renderArtwork(index) {
          const ink =
            '<rect x="' + (index * 10) / pointsPerUnit + '" y="176" width="24" height="24" fill="#ff0000"/>';
          return {
            width: 100,
            height: 100,
            sourceX: 0,
            sourceY: 0,
            documentVisible: true,
            warnings: [],
            pattern,
            ink,
            svg: sheetSVG({ width: 100, height: 100 }, pattern + ink),
          };
        },
        async render() {
          return assert.fail('Unexpected raster fallback');
        },
      },
      pages.map((_, i) => i + 1),
      undefined,
      signal,
      (warnings) => assert.deepEqual(warnings, []),
      () => {},
      { maxBytes },
    );
  const bytes = await build(16 << 10);
  const doc = await PDFDocument.load(bytes);
  // Each sheet has its own handwriting overlay. Only one copy of the paper is embedded.
  const forms = doc.context
    .enumerateIndirectObjects()
    .filter(
      ([, obj]) => obj instanceof PDFStream && obj.dict.get(PDFName.of('Subtype')) === PDFName.of('Form'),
    );
  assert.equal(forms.length, pages.length + 1);
  await inspect(bytes, async (pdf) => {
    for (const i of [0, 5]) {
      const pixel = await colors(await pdf.getPage(i + 1));
      assert.deepEqual(pixel(10 * i + 4, 60), [255, 0, 0]);
      assert.deepEqual(pixel(2, 12), [128, 128, 128]);
      assert.deepEqual(pixel(7, 12), [255, 255, 255]);
    }
  });
  await assert.rejects(build(bytes.length - 100), /export limit/);
});
