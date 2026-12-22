// Synthetic PDF layers. Run after pnpm build:renderer.
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { dirname, resolve } from 'node:path';
import { test } from 'node:test';
import { createCanvas, loadImage } from '@napi-rs/canvas';
import {
  PDFArray,
  PDFDict,
  PDFDocument,
  PDFName,
  PDFObjectCopier,
  PDFPage,
  PDFStream,
  PDFString,
} from 'pdf-lib';
import { getDocument } from 'pdfjs-dist/legacy/build/pdf.mjs';
import { copyOptionalContent } from '../src/export/optionalContent.ts';

const name = PDFName.of;
async function layered() {
  const doc = await PDFDocument.create();
  const c = doc.context;
  const group = (title: string) => c.register(c.obj({ Type: 'OCG', Name: PDFString.of(title) }));
  const shown = group('Shown'),
    hidden = group('Hidden'),
    unused = group('Excluded');
  const policy = c.register(c.obj({ Type: 'OCMD', OCGs: [shown], P: 'AllOff' }));
  const font = c.register(c.obj({ Type: 'Font', Subtype: 'Type1', BaseFont: 'Helvetica' }));
  const text = (s: string, y: number) => 'BT /F1 12 Tf 15 ' + y + ' Td (' + s + ') Tj ET\n';
  const form = c.register(
    c.flateStream(text('Hidden form', 100), {
      Type: 'XObject',
      Subtype: 'Form',
      BBox: [0, 0, 300, 240],
      Resources: { Font: { F1: font } },
      OC: hidden,
    }),
  );
  function add(data: string, resources: object = {}) {
    const page = doc.addPage([300, 240]);
    page.node.set(PDFName.Resources, c.obj({ Font: { F1: font }, ...resources }));
    page.node.set(PDFName.Contents, c.register(c.stream(data)));
    return page;
  }
  const first = add(
    text('First', 220) +
      '/OC /On BDC 1 0 0 rg 180 0 120 240 re f 0 0 0 rg\n' +
      text('Visible', 185) +
      '/OC /Off BDC /Span BMC 0 0 1 rg 0 0 300 240 re f\n' +
      text('Hidden', 145) +
      'EMC /OC /On BDC\n' +
      text('Nested', 120) +
      'EMC EMC EMC\n' +
      '/OC /Policy BDC\n' +
      text('Hidden policy', 80) +
      'EMC\n' +
      text('Last', 25),
    { Properties: { On: shown, Off: hidden, Policy: policy } },
  );
  first.node.addAnnot(
    c.register(
      c.obj({
        Type: 'Annot',
        Subtype: 'Link',
        Rect: [10, 20, 70, 50],
        A: { S: 'SetOCGState', State: ['ON', hidden], PreserveRB: true },
      }),
    ),
  );
  add('/Layer Do\n' + text('After form', 35), { XObject: { Layer: form } });
  add(text('Plain', 200));
  const omitted = add(text('Excluded page', 120), { Properties: { Other: unused } });
  // A catalog must never pull in a page or layer outside the export.
  doc.catalog.set(
    name('OCProperties'),
    c.obj({
      OCGs: [shown, hidden, unused],
      D: {
        BaseState: 'OFF',
        ON: [shown],
        OFF: [hidden, unused],
        RBGroups: [c.register(c.obj([shown, hidden, unused]))],
        AS: [{ Event: 'View', Category: ['View'], OCGs: [hidden, unused], Extra: omitted.ref }],
        Order: [unused, shown, hidden],
        Extra: omitted.ref,
      },
      Configs: [{ Extra: omitted.ref }],
    }),
  );
  return doc.save();
}

function run(action: string, pdf: Uint8Array, pages: number[], hideOriginal = false) {
  const renderer = resolve(process.env.RMCSV_TEST_RENDERER ?? 'renderer-dist/render.mjs');
  const entries = new Map<string, Uint8Array>([
    ['book.content', Buffer.from('{}')],
    ['book.pdf', pdf],
  ]);
  if (hideOriginal) {
    entries.set('book.content', Buffer.from('{"pages":["one"]}'));
    entries.set(
      'book/one.rm',
      Buffer.concat([
        Buffer.from('reMarkable .lines file, version=6          '),
        Buffer.from([10, 0, 0, 0, 0, 1, 1, 13, 0x3c, 5, 0, 0, 0, 0x1f, 1, 1, 0x21, 0]),
      ]),
    );
  }
  const files = [...entries].map(([path, data]) => ({ path, size: data.length }));
  const header = JSON.stringify({ id: 'book', action, pages, files, width: 300 });
  const result = spawnSync(
    process.execPath,
    [
      '--permission',
      '--allow-fs-read=' + process.cwd(),
      '--allow-fs-read=' + dirname(renderer),
      '--allow-addons',
      '--disallow-code-generation-from-strings',
      renderer,
    ],
    { input: Buffer.concat([Buffer.from(header + '\n'), ...entries.values()]), timeout: 20_000 },
  );
  assert.equal(result.status, 0, result.stderr.toString());
  return JSON.parse(result.stdout.toString());
}

async function checkColor(pdf: Uint8Array, page: number) {
  const image = await loadImage(Buffer.from(run('render', pdf, [page]).images[0], 'base64'));
  const context = createCanvas(image.width, image.height).getContext('2d');
  context.drawImage(image, 0, 0);
  const [r, g, b] = context.getImageData(230, 120, 1, 1).data;
  assert(r > 245 && g < 10 && b < 10, 'visible red layer was lost or hidden blue layer revealed');
}

test('only visible, structurally matched optional text enters search', async () => {
  const pdf = await layered();
  const result = run('text', pdf, [1, 3, 1]);
  assert.deepEqual(result.text, ['First\nVisible\nLast', 'Plain', 'First\nVisible\nLast']);
  assert.deepEqual(result.warnings, []);
  const form = run('text', pdf, [2, 3]);
  assert.deepEqual(form.text, ['', 'Plain']);
  assert.match(form.warnings.join(' '), /layer visibility/);
  const onlyForm = Buffer.from(run('pdf', pdf, [2]).pdf, 'base64');
  assert.deepEqual(run('text', onlyForm, [1]).text, ['']);
});

test('selected PDF exports preserve default visibility without bringing over omitted pages', async () => {
  const pdf = await layered();
  await checkColor(pdf, 1);
  const result = run('pdf', pdf, [3, 1, 1]);
  const bytes = Buffer.from(result.pdf, 'base64');
  await checkColor(bytes, 2);
  assert.deepEqual(run('text', bytes, [1, 2, 3]).text, [
    'Plain',
    'First\nVisible\nLast',
    'First\nVisible\nLast',
  ]);
  const doc = await PDFDocument.load(bytes);
  const config = doc.catalog.lookup(name('OCProperties'), PDFDict);
  assert.equal(config.lookup(name('OCGs'), PDFArray).size(), 2);
  const defaults = config.lookup(name('D'), PDFDict);
  assert.equal(defaults.lookup(name('OFF'), PDFArray).size(), 1);
  const rule = defaults.lookup(name('AS'), PDFArray).lookup(0, PDFDict);
  assert.equal(rule.lookup(name('OCGs'), PDFArray).size(), 1);
  assert(!rule.has(name('Extra')));
  let pages = 0;
  for (const [, obj] of doc.context.enumerateIndirectObjects()) {
    if (obj instanceof PDFDict && obj.lookup(PDFName.Type) === name('Page')) pages++;
    if (obj instanceof PDFStream) assert(!Buffer.from(obj.getContents()).includes('Excluded page'));
  }
  assert.equal(pages, 3);
  const hidden = Buffer.from(run('pdf', pdf, [1], true).pdf, 'base64');
  assert(!(await PDFDocument.load(hidden)).catalog.has(name('OCProperties')));
  assert.deepEqual(run('text', hidden, [1]).text, ['']);
});

async function switchLayer(bytes: Uint8Array, copies: number) {
  const task = getDocument({ data: Uint8Array.from(bytes), useWorkerFetch: false, verbosity: 0 });
  try {
    const pdf = await task.promise;
    const config = await pdf.getOptionalContentConfig();
    const visible = () => [...config].flatMap(([, group]) => (group.visible ? [group.name] : []));
    const expected = Array<string>(copies).fill('Shown');
    assert.deepEqual(visible(), expected);
    for (let i = 0; i < copies; i++) {
      const [link] = await (await pdf.getPage(i + 1)).getAnnotations();
      config.setOCGState(link.setOCGState);
      expected[i] = 'Hidden';
      assert.deepEqual(visible(), expected);
    }
  } finally {
    await task.destroy();
  }
}

test('radio layer links toggle only the selected layers of their own source', async () => {
  const bytes = await layered();
  await switchLayer(bytes, 1);
  await switchLayer(Buffer.from(run('pdf', bytes, [1]).pdf, 'base64'), 1);

  // Merge the first sheets of two independent sources with identical layer names.
  const output = await PDFDocument.create();
  for (let i = 0; i < 2; i++) {
    const input = await PDFDocument.load(bytes);
    const copier = PDFObjectCopier.for(input.context, output.context);
    const node = copier.copy(input.getPage(0).node);
    output.addPage(PDFPage.of(node, output.context.register(node), output));
    copyOptionalContent(input, output, [1], copier);
  }
  const props = output.catalog.lookup(name('OCProperties'), PDFDict);
  const groups = props.lookup(name('D'), PDFDict).lookup(name('RBGroups'), PDFArray);
  assert.equal(props.lookup(name('OCGs'), PDFArray).size(), 4);
  assert.equal(groups.size(), 2);
  for (let i = 0; i < 2; i++) assert.equal(groups.lookup(i, PDFArray).size(), 2);
  await switchLayer(await output.save(), 2);

  const single = await PDFDocument.load(Buffer.from(run('pdf', bytes, [2]).pdf, 'base64'));
  const defaults = single.catalog.lookup(name('OCProperties'), PDFDict).lookup(name('D'), PDFDict);
  assert.equal(defaults.lookupMaybe(name('RBGroups'), PDFArray)?.size() ?? 0, 0);
});
