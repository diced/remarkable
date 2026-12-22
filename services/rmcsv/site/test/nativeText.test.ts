// Run after pnpm build:renderer. All scenes and PDF pages are synthetic.
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { dirname, resolve } from 'node:path';
import { test } from 'node:test';
import { createCanvas, loadImage } from '@napi-rs/canvas';
import { degrees, PDFDocument, rgb } from 'pdf-lib';
import { createServer } from 'vite';

const header = Buffer.from('reMarkable .lines file, version=6          ');
const join = (...parts: (Uint8Array | number)[]) =>
  Buffer.concat(parts.map((part) => (typeof part === 'number' ? Buffer.from([part]) : part)));
const word = (n: number) => Buffer.from([n, n >>> 8, n >>> 16, n >>> 24]);
const sub = (tag: number, data: Buffer) => join(tag, word(data.length), data);
const block = (kind: number, data: Buffer) => join(word(data.length), 0, 1, 1, kind, data);

function typed(text: string, style?: number) {
  const bytes = Buffer.from(text);
  const length =
    bytes.length < 128 ? Buffer.from([bytes.length]) : Buffer.from([bytes.length | 128, bytes.length >>> 7]);
  const span = sub(0x6c, join(length, 1, bytes));
  const row = sub(0x0c, join(0x2f, 1, 1, 0x3f, 0, 0, 0x4f, 0, 0, 0x54, word(0), span));
  const items = sub(0x1c, sub(0x1c, join(1, row)));
  const format = style ? join(1, 0, 0, 0x1f, 1, 1, sub(0x2c, join(0, style))) : join(0);
  const styles = sub(0x2c, sub(0x1c, format));
  const width = Buffer.alloc(4);
  width.writeFloatLE(600);
  return block(7, join(0x1f, 0, 0, sub(0x2c, join(items, styles)), sub(0x3c, Buffer.alloc(16)), 0x44, width));
}

function visibility(visible: number, counter: number, author = 1, tag = 0x3c) {
  return block(13, sub(tag, join(0x1f, author, counter, 0x21, visible)));
}

function invoke(action: string, scenes: Buffer[], pdf?: Uint8Array, pages: number[] = [], width = 192) {
  const renderer = resolve(process.env.RMCSV_TEST_RENDERER ?? 'renderer-dist/render.mjs');
  const inputs = new Map<string, Uint8Array>();
  const names = scenes.map((_, i) => 'sheet' + i);
  inputs.set('book.content', Buffer.from(JSON.stringify({ pages: names })));
  if (pdf) inputs.set('book.pdf', pdf);
  scenes.forEach((data, i) => inputs.set('book/' + names[i] + '.rm', data));
  const files = [...inputs].map(([path, data]) => ({ path, size: data.length }));
  const manifest = JSON.stringify({ id: 'book', action, pages, files, width });
  return spawnSync(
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
      env: { DISABLE_SYSTEM_FONTS_LOAD: '1', NODE_ENV: 'production', LANG: 'C.UTF-8' },
      input: Buffer.concat([Buffer.from(manifest + '\n'), ...inputs.values()]),
      timeout: 20_000,
      maxBuffer: 16 << 20,
    },
  );
}

function read(...args: Parameters<typeof invoke>) {
  const result = invoke(...args);
  assert.equal(result.status, 0, result.stderr.toString());
  return JSON.parse(result.stdout.toString());
}

async function source(count: number) {
  const doc = await PDFDocument.create();
  for (let i = 1; i <= count; i++) {
    const page = doc.addPage([300, 400]);
    page.drawRectangle({ ...page.getSize(), color: rgb(1, 0, 0) });
    page.drawText('Source ' + i, { x: 10, y: 20 });
  }
  return doc.save();
}

test('handwriting-heavy pages retain complete typed text and only visible source text in request order', async () => {
  const samples = sub(0x5c, Buffer.alloc(120_000 * 24));
  const pen = join(3, 0x14, word(17), 0x24, word(0), 0x38, Buffer.alloc(8), 0x44, word(0));
  const parent = join(0x1f, 0, 1, 0x2f, 2, 1, 0x3f, 0, 0, 0x4f, 0, 0, 0x54, word(0));
  const stroke = block(5, join(parent, sub(0x6c, join(pen, samples, 0x6f, 2, 1))));
  const text = 'Étude — 予定\n\n' + 'A paragraph with spaces. '.repeat(20) + '\nFinal line';
  const scenes = [
    join(header, stroke, typed(text), visibility(0, 5)),
    join(header, typed('Before ink'), stroke, visibility(0, 4, 1, 0x2c)),
    join(header, stroke, visibility(0, 7)),
  ];
  const result = read('text', scenes, await source(3), [2, 1, 3, 2]);
  assert.deepEqual(result.warnings, []);
  assert.deepEqual(result.text, ['Source 2\n\nBefore ink', text, '', 'Source 2\n\nBefore ink']);
});

test('stale and damaged visibility records cannot reveal a hidden PDF in search, previews or exports', async () => {
  const scenes = [
    join(header, visibility(0, 8), visibility(1, 7, 9)),
    join(header, visibility(0, 7, 2), visibility(1, 7, 1)),
    join(header, visibility(2, 3), visibility(1, 4)),
    join(header, block(13, sub(0x3c, join(0x1f, 2, 3, 0x21)))),
    join(header, visibility(0, 6), visibility(1, 6)),
    join(header, visibility(1, 5), visibility(0, 1)),
  ];
  const pdf = await source(scenes.length);
  const pages = [1, 2, 3, 4, 5, 6];
  const expected = ['', '', '', '', '', 'Source 6'];
  const result = read('text', scenes, pdf, pages);
  assert.match(result.warnings.join(' '), /visibility/);
  assert.deepEqual(result.text, expected);
  const exported = Buffer.from(read('pdf', scenes, pdf, pages).pdf, 'base64');
  assert.deepEqual(read('text', [], exported).text, expected);
  for (const preview of [read('render', scenes, pdf, pages), read('render', [], exported, pages)]) {
    assert.equal(preview.images.length, expected.length);
    for (const [i, encoded] of preview.images.entries()) {
      const ctx = createCanvas(192, 256).getContext('2d');
      ctx.drawImage(await loadImage(Buffer.from(encoded, 'base64')), 0, 0);
      const [r, g, b] = ctx.getImageData(100, 100, 1, 1).data;
      assert(r > 240 && (expected[i] ? g < 10 && b < 10 : g > 240 && b > 240), 'sheet ' + (i + 1));
    }
  }
});

test('kerning in exported vector text preserves word boundaries on reimport', () => {
  // Tj without kerning produced "AVATARTown" and "ToToToToToTATATA"
  // because words extended past their measured end and covered the space.
  const lines = [
    'AVATAR Town Plan',
    'ToToToToTo TATATA',
    'AVAVAVAVAV X',
    'AVAVAVAVAV AVAVAVAVAV.',
    'AVATAR F',
  ];
  const source = lines.map((line, i) => join(header, typed(line, i === lines.length - 1 ? 2 : undefined)));
  const result = read('pdf', source);
  assert.deepEqual(result.warnings, []);
  const exported = Buffer.from(result.pdf, 'base64');
  assert.deepEqual(read('text', [], exported).text, lines);
});

test('extended Latin font runs keep searchable WinAnsi text and rasterize unsupported glyphs', () => {
  const lines = ['Škoda & Žižek', 'ašb cžd aŸb ƒ10', 'Šša Žžb ŸƒY', 'AŸAŸAŸ B', 'F. Žižek ŸŸŸ B'];
  const source = lines.map((line, i) => join(header, typed(line, i === lines.length - 1 ? 2 : undefined)));
  const result = read('pdf', source);
  assert.deepEqual(result.warnings, []);
  assert.deepEqual(read('text', [], Buffer.from(result.pdf, 'base64')).text, lines);
  // These letters use the same preview font but have no WinAnsi encoding.
  const unsupported = read('pdf', [join(header, typed('Łódź & Česká'))]);
  assert.deepEqual(unsupported.warnings, ['Typed notebook text is rasterized in this PDF.']);
});

test('an unreadable scene omits only that sheet, including its potentially hidden PDF text', async () => {
  const pdf = await source(3);
  const scenes = [join(header, typed('First')), Buffer.from('broken page'), join(header, typed('Last'))];
  const mixed = read('text', scenes, pdf, [3, 2, 1, 2]);
  assert.deepEqual(mixed.text, ['Source 3\n\nLast', '', 'Source 1\n\nFirst', '']);
  assert.equal(mixed.warnings.length, 1);
  assert.match(mixed.warnings[0], /unreadable/);
  assert.deepEqual(read('text', scenes, pdf, [3, 1]).warnings, []);
});

test('PDF form boundaries separate disjoint lines without splitting horizontal or rotated words', async () => {
  const doc = await PDFDocument.create();
  const page = doc.addPage([450, 600]);
  page.drawText('first page', { x: 20, y: 500 });
  async function form(text: string, x: number, y: number, angle = 0) {
    const input = await PDFDocument.create();
    const line = input.addPage([100, 60]);
    line.drawText(text, { x: 0, y: 30, size: 12 });
    page.drawPage(await doc.embedPage(line), { x, y, rotate: degrees(angle) });
  }
  await form('Meet', 20, 400);
  await form('ing', 47, 401);
  await form('Rot', 100, 200, 90);
  await form('ated', 100, 218, 90);
  await form('next', 125, 200, 90);
  assert.deepEqual(read('text', [], await doc.save()).text, ['first page\nMeeting\nRotated\nnext']);
});

test('text extraction still bounds skipped blocks and rejects truncated samples', () => {
  for (const scene of [
    join(header, block(5, Buffer.alloc((4 << 20) + 1))),
    join(header, block(7, Buffer.alloc((384 << 10) + 1))),
    join(header, Buffer.alloc(75_001 * 8)),
    join(header, word(1234), 0, 1, 1, 5),
    join(
      Buffer.from('reMarkable .lines file, version=5          '),
      word(1),
      word(1),
      Buffer.alloc(20),
      word(1),
    ),
  ]) {
    const result = invoke('text', [scene]);
    assert.equal(result.status, 1);
    assert.equal(result.stdout.length, 0);
  }
});

test('an oversized deletion span stays bounded before expanding native text', () => {
  const data = typed('gone');
  const at = data.indexOf(Buffer.from([0x54, 0, 0, 0, 0]));
  assert(at > 0);
  data.writeUInt32LE((384 << 10) + 1, at + 1);
  const result = invoke('text', [join(header, data)]);
  assert.equal(result.status, 1);
  assert.equal(result.stdout.length, 0);
});

test('the scene cache retries a failed font load but retains permanent glyph warnings', async (t) => {
  const vite = await createServer({
    configFile: false,
    server: { middlewareMode: true, watch: null, ws: false },
    optimizeDeps: { noDiscovery: true },
  });
  t.after(() => vite.close());
  const { nativeArtwork } = await vite.ssrLoadModule('/src/render/nativeInk.ts');
  const { assembleNativeScene } = await vite.ssrLoadModule('/src/render/native.ts');
  const { SceneCache } = await vite.ssrLoadModule('/src/render/sceneCache.ts');
  let attempts = 0;
  class FontFace {
    name: string;
    constructor(name: string) {
      this.name = name;
    }
    async load() {
      if (this.name === 'Notebook-greek' && ++attempts === 1) throw Error('Temporary load failure');
      return this;
    }
  }
  class OffscreenCanvas {
    getContext() {
      return { measureText: () => ({ width: 10 }) };
    }
  }
  Object.assign(globalThis, { self: { fonts: new Set() }, FontFace, OffscreenCanvas });
  t.after(() => {
    for (const key of ['self', 'FontFace', 'OffscreenCanvas']) Reflect.deleteProperty(globalThis, key);
  });
  const cache = new SceneCache(t.signal);
  const get = (page: { id: string }) =>
    cache.get(page, t.signal, async () =>
      assembleNativeScene(await nativeArtwork(join(header, typed(page.id))), {}),
    );
  const greek = { id: 'δοκιμή' };
  const first = await get(greek);
  assert(first.retryable && first.warnings.length && !cache.has(greek) && cache.hasMarks(greek));
  const retry = await get(greek);
  assert.match(retry.typed, /font-family="Notebook-greek"/);
  assert.deepEqual(retry.warnings, []);
  assert.equal(retry, await get(greek));
  assert.equal(attempts, 2);
  const unsupported = { id: '予定' };
  const missing = await get(unsupported);
  assert(!missing.retryable && missing.warnings.length);
  assert.equal(missing, await get(unsupported));
});

test('non-WinAnsi text uses a separate image layer and preserves the source text', async () => {
  const pdf = await source(1);
  const scenes = [join(header, typed('予定'))];
  const preview = read('render', scenes, pdf, [1]);
  const result = read('pdf', scenes, pdf);
  for (const reply of [preview, result])
    assert.match(reply.warnings.join(' '), /offline fonts.*read_pages.*ocr/);
  assert(result.warnings.includes('Typed notebook text is rasterized in this PDF.'));
  assert.deepEqual(read('text', scenes, pdf).text, ['Source 1\n\n予定']);
  const bytes = Buffer.from(result.pdf, 'base64');
  assert.equal(read('text', [header], bytes).text[0], 'Source 1');
});

async function pixels(encoded: string) {
  const image = await loadImage(Buffer.from(encoded, 'base64'));
  const ctx = createCanvas(image.width, image.height).getContext('2d');
  ctx.drawImage(image, 0, 0);
  return (x: number, y: number, w: number, h: number) =>
    ctx
      .getImageData(x, y, w, h)
      .data.filter((_, i) => i % 4 === 0)
      .map((v) => Number(v < 170));
}

test('offline glyph runs distinguish different letters in each bundled script even inside Latin words', async () => {
  const pairs = ['αβ', 'ἀἄ', 'ЖЯ', 'ѠѢ', 'ŁČ', 'ộễ', 'कह'];
  const scenes = [0, 1].map((i) => join(header, typed(pairs.map((pair) => 'a' + pair[i] + 'b').join('\n'))));
  const preview = read('render', scenes, undefined, [1, 2], 702);
  assert.deepEqual(preview.warnings, []);
  const { pdf, warnings } = read('pdf', scenes);
  assert.deepEqual(warnings, ['Typed notebook text is rasterized in this PDF.']);
  const exported = read('render', [], Buffer.from(pdf, 'base64'), [1, 2], 702);
  for (const reply of [preview, exported]) {
    const [left, right] = await Promise.all(reply.images.map(pixels));
    for (const [i, pair] of pairs.entries()) {
      // The same generic missing-glyph box would produce identical pixels.
      const y = Math.round(i * 34.8);
      assert.notDeepEqual(left(350, y, 80, 25), right(350, y, 80, 25), pair);
    }
  }
});

test('task boxes remain distinct vector shapes without a symbol font', async () => {
  const scenes = [6, 7].map((style) => join(header, typed('Task', style)));
  const { pdf, warnings } = read('pdf', scenes);
  assert.deepEqual(warnings, []);
  const images = read('render', [], Buffer.from(pdf, 'base64'), [1, 2], 702).images;
  const [open, done] = await Promise.all(images.map(pixels));
  assert.notDeepEqual(open(360, 6, 9, 9), done(360, 6, 9, 9));
});

test('malformed root text warns even when the PDF can be read', async () => {
  const reply = read('text', [join(header, block(7, Buffer.alloc(1)))], await source(1));
  assert.deepEqual(reply.text, ['Source 1']);
  assert.match(reply.warnings.join(' '), /typed notebook text could not be decoded/);
  assert.equal(reply.truncated, undefined);
});

test('text output identifies omitted pages so the caller can request complete text separately', () => {
  const note = 'café "notes"\n'.repeat(500) + 'end';
  const scenes = [join(header, typed(note))];
  const reply = read('text', scenes, undefined, Array(2500).fill(1));
  assert.equal(reply.truncated, true);
  assert.match(reply.warnings.join(' '), /truncated/);
  assert.equal(reply.text.length, 2500);
  assert.equal(reply.text.at(-1), '');
  const single = read('text', scenes);
  assert.equal(single.truncated, undefined);
  assert.deepEqual(single.text, [note]);
});

test('an exact fit followed by blank pages is not truncated', () => {
  // Each pair consumes one nonempty string and two three-byte JSON slots.
  const count = 2032;
  const note = 'a'.repeat(((16 << 20) - 1024) / count - 6);
  const pages = [...Array(count).fill(1), ...Array(count).fill(2)];
  const reply = read('text', [join(header, typed(note)), header], undefined, pages);
  assert.deepEqual(reply.warnings, []);
  assert.equal(reply.truncated, undefined);
  assert.equal(reply.text[count - 1], note);
  assert.equal(reply.text.at(-1), '');
});
