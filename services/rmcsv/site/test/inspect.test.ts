// Synthetic scenes and PDF navigation for the packaged renderer.
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { dirname, resolve } from 'node:path';
import { test } from 'node:test';
import { PDFDocument, PDFName, PDFString } from 'pdf-lib';

const join = (...parts: (number | Uint8Array)[]) =>
  Buffer.concat(parts.map((p) => (typeof p === 'number' ? Buffer.from([p]) : p)));
const word = (n: number) => Buffer.from([n, n >>> 8, n >>> 16, n >>> 24]);
const sub = (tag: number, data: Buffer) => join(tag, word(data.length), data);
const block = (kind: number, data: Buffer) => join(word(data.length), 0, 1, 1, kind, data);
const scene = (...blocks: Buffer[]) =>
  join(Buffer.from('reMarkable .lines file, version=6          '), ...blocks);
const visibility = (n: number) => sub(0x3c, join(0x1f, 1, 1, 0x21, n));
const hidden = scene(block(13, visibility(0)));

function checklist() {
  const bytes = Buffer.from('Title\nRead\nWrite');
  const span = sub(0x6c, join(bytes.length, 1, bytes));
  const row = sub(0x0c, join(0x2f, 1, 1, 0x3f, 0, 0, 0x4f, 0, 0, 0x54, word(0), span));
  const items = sub(0x1c, sub(0x1c, join(1, row)));
  // Style IDs refer to the preceding newline, or 0:0 for the first paragraph.
  const style = (id: number, code: number) => join(id ? 1 : 0, id, 0x1f, 1, 1, sub(0x2c, join(0, code)));
  const styles = sub(0x2c, sub(0x1c, join(3, style(0, 2), style(6, 6), style(11, 7))));
  const width = Buffer.alloc(4);
  width.writeFloatLE(600);
  return block(7, join(0x1f, 0, 0, sub(0x2c, join(items, styles)), sub(0x3c, Buffer.alloc(16)), 0x44, width));
}

const item = (parent: number) =>
  join(0x1f, 0, parent, 0x2f, 1, parent, 0x3f, 0, 0, 0x4f, 0, 0, 0x54, word(0));
function pen(tool: number, parent = 1) {
  const point = Buffer.alloc(24);
  point.writeFloatLE(4, 16);
  const style = join(3, 0x14, word(tool), 0x24, word(0), 0x38, Buffer.alloc(8), 0x44, word(0));
  return block(5, join(item(parent), sub(0x6c, join(style, sub(0x5c, point), 0x6f, 1, 7))));
}

function run(content: object, files: Record<string, Uint8Array>, pages: number[] = [], action = 'inspect') {
  const renderer = resolve(process.env.RMCSV_TEST_RENDERER ?? 'renderer-dist/render.mjs');
  const inputs = { 'test.content': Buffer.from(JSON.stringify(content)), ...files };
  const manifest = {
    id: 'test',
    action,
    pages,
    files: Object.entries(inputs).map(([path, data]) => ({ path, size: data.length })),
  };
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
    {
      input: Buffer.concat([Buffer.from(JSON.stringify(manifest) + '\n'), ...Object.values(inputs)]),
      maxBuffer: 8 << 20,
      timeout: 20_000,
    },
  );
  assert.equal(result.status, 0, result.stderr.toString());
  return JSON.parse(result.stdout.toString());
}

test('inspection distinguishes blank sheets, erasers, hidden groups, visible ink and typed tasks', () => {
  const content = { pages: ['empty', 'erased', 'hidden', 'marked', 'todo'], lastOpenedPage: 3 };
  const group = block(2, join(0x1f, 0, 2, sub(0x2c, join(0x1f, 1, 1, sub(0x2c, join(0, 1)))), visibility(0)));
  const child = block(4, join(item(1), sub(0x6c, join(2, 0x2f, 0, 2))));
  const files = {
    'test/empty.rm': scene(),
    'test/erased.rm': scene(pen(6)),
    'test/hidden.rm': scene(group, child, pen(17, 2)),
    'test/marked.rm': scene(pen(17)),
    'test/todo.rm': scene(checklist()),
  };
  assert.deepEqual(run(content, files), {
    count: 5,
    resume: 4,
    warnings: [],
    details: [
      { page: 1 },
      { page: 2 },
      { page: 3 },
      { page: 4, ink: true },
      { page: 5, heading: 'Title', typed: true, tasks: 1, done: 1 },
    ],
  });
  assert.deepEqual(run(content, files, [5], 'text').text, ['Title\n☐ Read\n☑ Write']);
});

test('capture geometry and glyph highlights count without fetching image bytes', () => {
  const key = Buffer.alloc(16, 12);
  const name = sub(0x2c, join(8, 1, Buffer.from('scan.png')));
  const record = sub(0x0c, join(key, sub(0x1c, name)));
  const names = block(14, sub(0x1c, join(1, record)));
  const quad = Buffer.alloc(64);
  [0, 0, 0, 0, 60, 0, 1, 0, 60, 60, 1, 1, 0, 60, 0, 1].forEach((v, i) => quad.writeFloatLE(v, i * 4));
  const capture = join(7, sub(0x1c, sub(0x2c, key)), sub(0x3c, join(16, quad)));
  const box = Buffer.alloc(32);
  box.writeDoubleLE(300, 16);
  box.writeDoubleLE(40, 24);
  const glyph = join(1, 0x44, word(3), sub(0x5c, join(0, 1)), sub(0x6c, join(1, box)));
  const files = {
    'test/image.rm': scene(names, block(15, join(item(1), sub(0x6c, capture)))),
    'test/glyph.rm': scene(block(3, join(item(1), sub(0x6c, glyph)))),
    'test/bad.rm': scene(block(7, Buffer.alloc(1))),
  };
  const info = run({ pages: ['image', 'glyph', 'bad'] }, files);
  assert.deepEqual(info.details, [
    { page: 1, ink: true },
    { page: 2, ink: true },
    { page: 3, unknown: true },
  ]);
  assert(info.warnings.length);
});

async function original() {
  const doc = await PDFDocument.create();
  const ctx = doc.context;
  const labels = ['Intro', 'Hidden', 'Chapter', 'Omitted'];
  const pages = labels.map(() => doc.addPage([300, 400]));
  const nums = labels.flatMap((label, i) => [i, { P: PDFString.of(label) }]);
  doc.catalog.set(PDFName.of('PageLabels'), ctx.obj({ Nums: nums }));
  // Hidden (2) and NoView (32) are the two flags tested by desktop markup.rs.
  for (const [i, flags] of [
    [0, 0],
    [1, 0],
    [2, 2],
    [2, 32],
  ]) {
    pages[i].node.addAnnot(
      ctx.register(
        ctx.obj({
          Type: 'Annot',
          Subtype: 'Ink',
          F: flags,
          Rect: [10, 10, 80, 80],
          InkList: [[15, 15, 60, 60]],
        }),
      ),
    );
  }
  pages[2].node.addAnnot(
    ctx.register(
      ctx.obj({
        Type: 'Annot',
        Subtype: 'Link',
        Rect: [10, 10, 80, 80],
        Dest: [pages[0].ref, 'Fit'],
      }),
    ),
  );
  const root = ctx.obj({ Type: 'Outlines' });
  const rootRef = ctx.register(root);
  doc.catalog.set(PDFName.of('Outlines'), rootRef);
  doc.catalog.set(PDFName.of('Dests'), ctx.obj({ chapter: [pages[2].ref, 'Fit'] }));
  const rows = labels.map((title, i) =>
    ctx.obj({
      Title: PDFString.of(title),
      Parent: rootRef,
      Dest: i === 2 ? PDFName.of('chapter') : [pages[i].ref, 'Fit'],
    }),
  );
  const refs = rows.map((row) => ctx.register(row));
  root.set(PDFName.of('First'), refs[0]);
  rows[0].set(PDFName.of('First'), refs[2]);
  rows[2].set(PDFName.of('Parent'), refs[0]);
  rows[0].set(PDFName.of('Next'), refs[1]);
  rows[1].set(PDFName.of('Next'), refs[3]);
  return doc.save();
}

test('labels, markup and direct or named bookmarks follow requested live, visible redirects', async () => {
  const row = (id: string, index: number, redir: number) => ({
    id,
    idx: { value: String(index) },
    redir: { value: redir },
  });
  const pages = [
    row('last', 5, 2),
    row('copy', 2, 0),
    row('cover', 1, 0),
    row('private', 3, 1),
    row('insert', 4, -1),
    row('other', 6, 3),
    row('hidden-copy', 7, 0),
    { ...row('deleted', 0, 0), deleted: { value: 1 } },
  ];
  const content = { cPages: { pages, lastOpened: { value: 'last' } }, lastOpenedPage: 0 };
  const files = { 'test.pdf': await original(), 'test/private.rm': hidden, 'test/hidden-copy.rm': hidden };
  const info = run(content, files, [5, 3, 4, 2, 1, 5, 7]);
  assert.deepEqual(info, {
    count: 7,
    resume: 5,
    warnings: [],
    details: [
      { page: 5, label: 'Chapter' },
      { page: 3, hidden: true },
      { page: 4 },
      { page: 2, label: 'Intro', markup: true },
      { page: 1, label: 'Intro', markup: true },
      { page: 5, label: 'Chapter' },
      { page: 7, hidden: true },
    ],
    outline: [
      { page: 2, title: 'Intro', depth: 0 },
      { page: 1, title: 'Intro', depth: 0 },
      { page: 5, title: 'Chapter', depth: 1 },
    ],
  });
  const uncertain = run(content, { ...files, 'test/private.rm': Buffer.from('invalid') }, [3]);
  assert.deepEqual(uncertain.details, [{ page: 3, unknown: true }]);
  assert(uncertain.warnings.length && !uncertain.outline);
});

test('inspection retains every requested page without unbounded outline expansion', async () => {
  const content = { pageCount: 20_000, redirectionPageMap: Array(20_000).fill(0) };
  const info = run(content, { 'test.pdf': await original() });
  assert.equal(info.details.length, 20_000);
  assert.deepEqual(info.details.at(-1), { page: 20_000, markup: true, label: 'Intro' });
  assert.equal(info.outline.length, 256);
  assert.match(info.warnings.join(' '), /bookmark/);
});

test('inspection counts visible stamps inside the rotated crop and honors PDF layer defaults', async () => {
  const doc = await PDFDocument.create();
  const ctx = doc.context;
  const layer = (name: string) => ctx.register(ctx.obj({ Type: 'OCG', Name: PDFString.of(name) }));
  const on = layer('On'),
    off = layer('Off'),
    unknown = layer('Unlisted');
  doc.catalog.set(PDFName.of('OCProperties'), ctx.obj({ OCGs: [on, off], D: { OFF: [off] } }));
  // A stamp can be entirely image-based. Inspection only needs the layer
  // surrounding its appearance, even when the worker skips image decoding.
  const image = ctx.register(
    ctx.stream(Uint8Array.of(255, 0, 0), {
      Type: 'XObject',
      Subtype: 'Image',
      Width: 1,
      Height: 1,
      ColorSpace: 'DeviceRGB',
      BitsPerComponent: 8,
    }),
  );
  const appearance = ctx.register(
    ctx.stream('q 100 0 0 100 0 0 cm /Stamp Do Q', {
      Type: 'XObject',
      Subtype: 'Form',
      BBox: [0, 0, 100, 100],
      Resources: { XObject: { Stamp: image } },
    }),
  );
  const allOn = ctx.register(ctx.obj({ Type: 'OCMD', OCGs: [on, off], P: 'AllOn' }));
  const unresolved = ctx.register(ctx.obj({ Type: 'OCMD', VE: ['Or', off, unknown] }));
  for (const [i, oc] of [on, off, unknown, on, unknown, allOn, unresolved].entries()) {
    const page = doc.addPage([400, 400]);
    page.node.addAnnot(
      ctx.register(
        ctx.obj({
          Type: 'Annot',
          Subtype: 'Stamp',
          Rect: [100, 100, 200, 200],
          OC: oc,
          AP: { N: appearance },
        }),
      ),
    );
    if (i === 2) page.setCropBox(0, 0, 80, 80);
    if (i === 3) {
      page.setCropBox(0, 0, 150, 150);
      page.node.set(PDFName.of('Rotate'), ctx.obj(90));
    }
  }
  const files = { 'test.pdf': await doc.save() };
  const info = run({}, files, [4, 2, 3, 1, 6]);
  assert.deepEqual(info.details, [
    { page: 4, markup: true },
    { page: 2 },
    { page: 3 },
    { page: 1, markup: true },
    { page: 6 },
  ]);
  assert.deepEqual(info.warnings, []);
  const uncertain = run({}, files, [5, 7]);
  assert.deepEqual(uncertain.details, [
    { page: 5, unknown: true },
    { page: 7, unknown: true },
  ]);
  assert.match(uncertain.warnings.join(' '), /annotations/);
});
