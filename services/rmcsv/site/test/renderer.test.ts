// Run after pnpm build:renderer with node --experimental-strip-types --test test/renderer.test.ts
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { test } from 'node:test';
import { createCanvas, loadImage } from '@napi-rs/canvas';
import { drawObject, PDFDocument, rgb } from 'pdf-lib';

const id = crypto.randomUUID();
const content = Buffer.from(JSON.stringify({ pages: ['sheet', 'blank'], pageCount: 2 }));

// A synthetic v5 page with one black horizontal stroke.
function ink(highlight = false) {
  const bytes = Buffer.alloc(43 + 8 + (24 + 48) * (highlight ? 2 : 1));
  let offset = bytes.write('reMarkable .lines file, version=5          ');
  const int = (value: number) => {
    offset = bytes.writeUInt32LE(value, offset);
  };
  const float = (value: number) => {
    offset = bytes.writeFloatLE(value, offset);
  };
  [1, highlight ? 2 : 1, 4, 0, 0].forEach(int);
  float(50);
  int(0);
  int(2);
  for (const x of [100, 1200]) [x, 400, 1, 0, 50, 1].forEach(float);
  if (highlight) {
    [5, 3, 0].forEach(int);
    float(180);
    [0, 2].forEach(int);
    for (const x of [100, 1200]) [x, 400, 1, 0, 180, 1].forEach(float);
  }
  return bytes;
}

// One live v6 root-text item with a single short ASCII span.
function typed(text: string) {
  const sub = (tag: number, bytes: number[]) => [tag, bytes.length, 0, 0, 0, ...bytes];
  const span = sub(0x6c, [text.length, 1, ...Buffer.from(text)]);
  const item = sub(0x0c, [0x2f, 1, 1, 0x3f, 0, 0, 0x4f, 0, 0, 0x54, 0, 0, 0, 0, ...span]);
  const items = sub(0x1c, sub(0x1c, [1, ...item]));
  const styles = sub(0x2c, sub(0x1c, [0]));
  const width = Buffer.alloc(4);
  width.writeFloatLE(600);
  const root = [
    0x1f,
    0,
    0,
    ...sub(0x2c, [...items, ...styles]),
    ...sub(0x3c, Array(16).fill(0)),
    0x44,
    ...width,
  ];
  return Buffer.concat([
    Buffer.from('reMarkable .lines file, version=6          '),
    Buffer.from([root.length, 0, 0, 0, 0, 1, 1, 7, ...root]),
  ]);
}

function run(
  pages: number[] | undefined,
  pdf?: Uint8Array,
  options: {
    scene?: Uint8Array | null;
    metadata?: Buffer;
    action?: string;
    width?: number;
    paths?: string[];
  } = {},
) {
  const { scene = ink(), metadata = content, ...fields } = options;
  const files = new Map<string, Uint8Array>([[id + '.content', metadata]]);
  if (scene) files.set(id + '/sheet.rm', scene);
  if (pdf) files.set(id + '.pdf', pdf);
  return invoke(files, { pages, ...fields });
}

function invoke(files: Map<string, Uint8Array>, fields: object) {
  const header = { id, ...fields, files: [...files].map(([path, data]) => ({ path, size: data.length })) };
  return spawnSync(
    process.execPath,
    [
      '--permission',
      '--allow-fs-read=' + process.cwd(),
      '--allow-addons',
      '--disallow-code-generation-from-strings',
      '--max-old-space-size=384',
      'renderer-dist/render.mjs',
    ],
    {
      env: { DISABLE_SYSTEM_FONTS_LOAD: '1', NODE_ENV: 'production', LANG: 'C.UTF-8' },
      input: Buffer.concat([Buffer.from(JSON.stringify(header) + '\n'), ...files.values()]),
      timeout: 20_000,
      maxBuffer: 5 << 20,
    },
  );
}

function read(...args: Parameters<typeof run>) {
  const result = run(...args);
  assert.equal(result.status, 0, result.stderr.toString());
  return JSON.parse(result.stdout.toString());
}

for (const pdf of [false, true]) {
  test(
    pdf ? 'annotations over PDF backgrounds in requested order' : 'ink and blank notebook sheets',
    async () => {
      let bytes;
      if (pdf) {
        const document = await PDFDocument.create();
        const red = document.addPage([450, 600]);
        red.drawRectangle({ width: 450, height: 600, color: rgb(1, 0, 0) });
        red.drawText('Test', { x: 30, y: 560, size: 24 });
        document.addPage([450, 600]).drawRectangle({ width: 450, height: 600, color: rgb(0, 0, 1) });
        bytes = await document.save();
      }
      const result = run([2, 1], bytes);
      assert.equal(result.status, 0, result.stderr.toString());
      const reply = JSON.parse(result.stdout.toString());
      assert.equal(reply.count, 2);
      assert.equal(reply.images.length, 2);
      for (const [index, data] of reply.images.entries()) {
        const encoded = Buffer.from(data, 'base64');
        assert(encoded.length <= 1 << 20);
        assert.equal(encoded.readUInt16BE(), 0xffd8);
        const image = await loadImage(encoded);
        const ctx = createCanvas(image.width, image.height).getContext('2d');
        ctx.drawImage(image, 0, 0);
        const pixel = (y: number) =>
          Array.from(ctx.getImageData(500, y, 1, 1).data.slice(0, 3)).map((value) => value > 180);
        const background = pdf ? [index === 1, false, index === 0] : [true, true, true];
        assert.deepEqual(pixel(1000), background);
        assert.deepEqual(pixel(410), index === 1 ? [false, false, false] : background);
      }
    },
  );
}

test('invalid page requests return no document data', () => {
  for (const pages of [[], [0], [3], Array(49).fill(1)]) {
    const result = run(pages);
    assert.equal(result.status, 1);
    assert.equal(result.stdout.length, 0);
  }
});

test('preview warnings follow the affected page through reordered and repeated requests', async () => {
  const doc = await PDFDocument.create();
  const page = doc.addPage([432, 576]);
  // A one-bit scan just over PDF.js's image limit.
  const scan = doc.context.flateStream(new Uint8Array(501 * 4000), {
    Type: 'XObject',
    Subtype: 'Image',
    Width: 4008,
    Height: 4000,
    ColorSpace: 'DeviceGray',
    BitsPerComponent: 1,
  });
  page.pushOperators(drawObject(page.node.newXObject('Scan', doc.context.register(scan))));
  doc.addPage([432, 576]);
  const files = new Map([
    [id + '.content', content],
    [id + '.pdf', Buffer.from(await doc.save())],
  ]);
  const fields = { pages: [2, 1, 1, 2], width: 256 };
  const worker = invoke(files, { ...fields, binary: true });
  assert.equal(worker.status, 0);
  const header = JSON.parse(worker.stdout.subarray(4, worker.stdout.indexOf(10)).toString());
  assert.deepEqual(header.pageWarnings, [[], [0], [0], []]);
  assert.equal(header.warnings.length, 1);
  assert.match(header.warnings[0], /16 megapixels/);
  const json = JSON.parse(invoke(files, fields).stdout.toString());
  assert.deepEqual(json.warnings, header.warnings);
});

test('partial cache misses share the full selection byte budget and identify compressed scans', async () => {
  const doc = await PDFDocument.create();
  const ctx = createCanvas(864, 1152).getContext('2d');
  const pixels = ctx.createImageData(864, 1152);
  let seed = 259;
  for (let i = 0; i < pixels.data.length; i += 4) {
    seed = Math.imul(seed, 1664525) + 1013904223;
    pixels.data[i] = seed >>> 24;
    pixels.data[i + 1] = (seed >>> 16) & 255;
    pixels.data[i + 2] = (seed >>> 8) & 255;
    pixels.data[i + 3] = 255;
  }
  ctx.putImageData(pixels, 0, 0);
  const scan = await doc.embedJpg(ctx.canvas.encodeSync('jpeg', 76));
  doc.addPage([432, 576]).drawImage(scan, { width: 432, height: 576 });
  doc.addPage([432, 576]);
  const files = new Map([
    [id + '.content', content],
    [id + '.pdf', Buffer.from(await doc.save())],
  ]);
  const fields = { pages: [1, 2], width: 1296, binary: true };
  function header(batchSize: number) {
    const worker = invoke(files, { ...fields, batchSize });
    assert.equal(worker.status, 0);
    const line = worker.stdout.subarray(0, worker.stdout.indexOf(10)).toString();
    assert(line.startsWith('RM1 '));
    return JSON.parse(line.slice(4));
  }
  const large = header(2),
    small = header(48);
  assert(large.lengths[0] > (16 << 20) / 48);
  assert(small.lengths[0] <= (16 << 20) / 48);
  assert.equal(small.lengths[1], large.lengths[1]);
  assert.deepEqual(small.reduced, [true, false]);
  for (const batchSize of [1, 2.5, 49]) assert.equal(invoke(files, { ...fields, batchSize }).status, 1);
});

test('48 requested images preserve ordering, target width, omitted sheet paths and resolution bounds', async () => {
  const pages = Array.from({ length: 48 }, (_, i) => (i % 2 === 0 ? 2 : 1));
  const reply = read(pages, undefined, {
    width: 256,
    paths: [id + '/unrequested.rm'],
    metadata: Buffer.from(JSON.stringify({ pages: ['sheet', 'blank', 'unrequested'] })),
  });
  assert.equal(reply.count, 3);
  assert.equal(reply.images.length, 48);
  assert.notEqual(reply.images[0], reply.images[1]);
  assert.equal(reply.images[1], reply.images[47]);
  const image = await loadImage(Buffer.from(reply.images[0], 'base64'));
  assert.equal(image.width, 256);
  assert.equal(image.height, Math.round((256 * 594) / 445));
  for (const width of [127, 3073]) assert.equal(run([1], undefined, { width }).status, 1);
  const old = read([2], undefined, { paths: [id + '/first.rm'], metadata: Buffer.from('{}') });
  assert.equal(old.count, 2);
});

async function checkHighlighter(base64: string) {
  const image = await loadImage(Buffer.from(base64, 'base64'));
  const ctx = createCanvas(image.width, image.height).getContext('2d');
  ctx.drawImage(image, 0, 0);
  const pixel = (y: number) => Array.from(ctx.getImageData(500, y, 1, 1).data.slice(0, 3));
  assert(
    pixel(410).every((v) => v < 32),
    'black handwriting remains visible',
  );
  const [r, g, b] = pixel(460);
  assert(r > 245 && g > 245 && b > 85 && b < 110, 'marker matches native yellow over white');
  assert(
    pixel(520).every((v) => v > 240),
    'outside stays white',
  );
}

test('highlighter preserves black ink in JPEG and vector PDF export', async () => {
  const scene = ink(true);
  await checkHighlighter(read([1], undefined, { scene }).images[0]);
  const exported = read([1], undefined, { action: 'pdf', scene });
  assert.deepEqual(exported.warnings, []);
  const bytes = Buffer.from(exported.pdf, 'base64');
  const document = await PDFDocument.load(bytes, { updateMetadata: false });
  assert.equal(document.getCreationDate(), undefined);
  assert.equal(document.getModificationDate(), undefined);
  assert.equal(read([1], undefined, { action: 'pdf', scene }).pdf, exported.pdf);
  assert.equal(document.getPageCount(), 1);
  assert(
    document.context.enumerateIndirectObjects().some(([, obj]) => obj.toString().includes('/Subtype /Form')),
  );
  await checkHighlighter(read([1], bytes, { scene: null, metadata: Buffer.from('{}') }).images[0]);
});

test('full text extraction and selected PDF exports preserve native order and original text', async () => {
  const document = await PDFDocument.create();
  for (const text of ['first page', 'second page'])
    document.addPage([450, 600]).drawText(text, { x: 20, y: 500 });
  const bytes = await document.save();
  const scene = typed('Meeting note');
  assert.deepEqual(read(undefined, bytes, { action: 'text', scene }).text, [
    'first page\n\nMeeting note',
    'second page',
  ]);
  assert.deepEqual(read([2, 1], undefined, { action: 'text', scene }).text, ['', 'Meeting note']);
  const complex = read([1], bytes, { action: 'pdf', scene });
  assert.deepEqual(complex.warnings, []);
  assert.deepEqual(
    read([], Buffer.from(complex.pdf, 'base64'), { action: 'text', metadata: Buffer.from('{}'), scene: null })
      .text,
    ['first page\nMeeting note'],
  );
  for (const pages of [[], [2, 1], [2]]) {
    const exported = read(pages, bytes, { action: 'pdf' });
    assert.equal(exported.count, 2);
    const selected = read([], Buffer.from(exported.pdf, 'base64'), {
      action: 'text',
      metadata: Buffer.from('{}'),
      scene: null,
    });
    assert.deepEqual(
      selected.text,
      (pages.length ? pages : [1, 2]).map((n) => (n === 1 ? 'first page' : 'second page')),
    );
  }
});

test('selective export embeds only the supplied JPEGs in their numbered order', async () => {
  function jpeg(width: number, height: number, color: string) {
    const ctx = createCanvas(width, height).getContext('2d');
    ctx.fillStyle = color;
    ctx.fillRect(0, 0, width, height);
    return ctx.canvas.encodeSync('jpeg', 90);
  }
  const first = jpeg(80, 40, 'red'),
    second = jpeg(40, 80, 'blue');
  const files = new Map([
    [id + '/2.jpg', second],
    [id + '/1.jpg', first],
  ]);
  const result = invoke(files, { action: 'pdf' });
  assert.equal(result.status, 0, result.stderr.toString());
  const output = JSON.parse(result.stdout.toString());
  assert.equal(output.count, 2);
  const bytes = Buffer.from(output.pdf, 'base64');
  assert(bytes.includes(first) && bytes.includes(second));
  const document = await PDFDocument.load(bytes, { updateMetadata: false });
  assert.equal(document.getCreationDate(), undefined);
  assert.equal(document.getModificationDate(), undefined);
  assert.deepEqual(
    document.getPages().map((page) => page.getWidth() / page.getHeight()),
    [2, 0.5],
  );
  files.delete(id + '/1.jpg');
  assert.equal(invoke(files, { action: 'pdf' }).status, 1);
});

test('a search shares notebook startup but isolates paths, text and warnings', () => {
  const data = new Map<string, Uint8Array>();
  const books = ['first', 'second', 'third'].map((id) => {
    const files = [
      [id + '.content', content],
      [id + '/sheet.rm', id === 'second' ? Buffer.from('unreadable') : typed(id + ' class')],
    ] as const;
    for (const [path, bytes] of files) data.set(path, bytes);
    return { id, action: 'text', files: files.map(([path, bytes]) => ({ path, size: bytes.length })) };
  });
  const run = () => invoke(data, { action: 'notebooks', books });
  const output = run();
  assert.equal(output.status, 0, output.stderr.toString());
  const result = JSON.parse(output.stdout.toString());
  assert.equal(result.count, 3);
  assert.deepEqual(
    result.books.map((b: { text: string[] }) => b.text),
    [
      ['first class', ''],
      ['', ''],
      ['third class', ''],
    ],
  );
  assert.deepEqual(
    result.books.map((b: { warnings: string[] }) => b.warnings.length),
    [0, 1, 0],
  );
  books[1].action = 'pdf';
  assert.notEqual(run().status, 0);
  books[1].action = 'text';
  books[1].files[1].path = 'other/sheet.rm';
  assert.notEqual(run().status, 0);
  books[1].files[1].path = 'second.pdf';
  assert.notEqual(run().status, 0);
  books[1].files[1].path = 'second/sheet.rm';
  books[1].files[1].size = 16 << 20;
  assert.notEqual(run().status, 0);
});

test('full text output retains a slot for every sheet of a large notebook', () => {
  const metadata = Buffer.from(JSON.stringify({ pageCount: 20_000 }));
  const reply = read([], undefined, { action: 'text', scene: null, metadata });
  assert.equal(reply.count, 20_000);
  assert.equal(reply.text.length, 20_000);
  assert.equal(reply.text.at(-1), '');
});

test('writing inserts do not depend on the adjacent PDF, while its original pages still require it', () => {
  const metadata = Buffer.from(JSON.stringify({ pages: ['sheet', 'blank'], redirectionPageMap: [-1, 0] }));
  for (const action of ['render', 'text', 'inspect', 'pdf']) {
    const damaged = Buffer.from('unreadable PDF');
    assert.equal(read([1], damaged, { action, metadata }).count, 2);
    assert.equal(read([1], undefined, { action, metadata, paths: [id + '.pdf'] }).count, 2);
    const result = run([2], undefined, { action, metadata, paths: [id + '.pdf'] });
    assert.equal(result.status, 1);
    assert.equal(result.stdout.length, 0);
  }
});

test('exported blank sheets can be embedded by a second PDF reader', async () => {
  const result = read([2], undefined, { action: 'pdf' });
  const source = await PDFDocument.load(Buffer.from(result.pdf, 'base64'));
  const dest = await PDFDocument.create();
  const blank = await dest.embedPage(source.getPage(0));
  dest.addPage([blank.width, blank.height]).drawPage(blank);
  const bytes = await dest.save();
  assert.equal((await PDFDocument.load(bytes)).getPageCount(), 1);
});
