// Run from site/ after building the renderer. Pass a page count for PDF,
// or a page count and pixel width for JPEGs. No vault or tablet required.
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { dirname, resolve } from 'node:path';
import { PDFDocument } from 'pdf-lib';

type Point = [x: number, y: number, width: number, pressure?: number, speed?: number];
type Stroke = [tool: number, color: number, samples: Point[]];

function curve(y: number, width: number, variable = false): Point[] {
  return Array.from({ length: 480 }, (_, i) => [
    140 + 2.35 * i + 30 * Math.sin(i * 0.216),
    y + 46 * Math.cos(i * 0.216) + 18 * Math.sin(i * 0.064),
    width * (variable ? 1 + 0.65 * Math.cos(i * 0.15) : 1),
    0.5 + 0.45 * Math.sin(i * 0.05),
    8 + 6 * Math.sin(i * 0.14),
  ]);
}

const line = (y: number, w: number): Point[] => [
  [120, y, w],
  [1280, y, w],
];
const strokes: Stroke[] = [
  [17, 0, curve(180, 3)],
  [16, 7, curve(380, 15, true)],
  [12, 6, curve(580, 13, true)],
  [14, 0, curve(780, 5, true)],
  [15, 6, curve(980, 7, true)],
  [21, 7, curve(1180, 11, true)],
  [17, 6, curve(1380, 4)],
  [18, 3, line(1380, 80)],
  [17, 0, line(1660, 5)],
  [18, 4, line(1660, 68)],
  [
    18,
    5,
    [
      [730, 1570, 45],
      [730, 1770, 45],
    ],
  ],
  [
    17,
    6,
    [
      [830, 1520, 9],
      [830, 1810, 9],
    ],
  ],
];

function word(n: number) {
  const b = Buffer.alloc(4);
  b.writeUInt32LE(n);
  return b;
}
function sub(tag: number, data: Buffer) {
  return Buffer.concat([Buffer.from([tag]), word(data.length), data]);
}
function block(kind: number, data: Buffer, version = 1) {
  return Buffer.concat([word(data.length), Buffer.from([0, 1, version, kind]), data]);
}
function item(parent: number, current: number, left: number) {
  return Buffer.from([
    0x1f,
    0,
    parent,
    0x2f,
    Number(current >= 10),
    current,
    0x3f,
    Number(left >= 10),
    left,
    0x4f,
    0,
    0,
    0x54,
    0,
    0,
    0,
    0,
  ]);
}

// Generate 512 distinct v6 pages. Each uses the same pen set, with a
// different origin to exercise placement and avoid repeated-page hits.
function sheet(index: number) {
  const parts = [
    Buffer.from('reMarkable .lines file, version=6          '),
    block(
      1,
      Buffer.concat([Buffer.from([0x1f, 0, 2, 0x2f, 0, 2, 0x31, 0]), sub(0x4c, Buffer.from([0x1f, 0, 1]))]),
    ),
    block(4, Buffer.concat([item(1, 3, 0), sub(0x6c, Buffer.from([2, 0x2f, 0, 2]))])),
  ];
  strokes.forEach(([tool, color, samples], i) => {
    // Compact samples carry x, y, speed, width, direction and pressure.
    const data = Buffer.alloc(samples.length * 14);
    samples.forEach(([x, y, w, p = 0.8, s = 5], j) => {
      const pos = 14 * j;
      data.writeFloatLE(x + (index % 17) - 8 - 702, pos);
      data.writeFloatLE(y + (index % 31) - 15, pos + 4);
      data.writeUInt16LE(Math.floor(s * 4), pos + 8);
      data.writeUInt16LE(Math.round(w * 4), pos + 10);
      data[pos + 13] = Math.round(p * 255);
    });
    const pen = Buffer.concat([
      Buffer.from([3, 0x14]),
      word(tool),
      Buffer.from([0x24]),
      word(color),
      Buffer.from([0x38, 0, 0, 0, 0, 0, 0, 240, 63, 0x44, 0, 0, 0, 0]),
      sub(0x5c, data),
      Buffer.from([0x6f, 1, i + 10]),
    ]);
    parts.push(block(5, Buffer.concat([item(2, i + 10, i ? i + 9 : 0), sub(0x6c, pen)]), 2));
  });
  return Buffer.concat(parts);
}

const count = Number(process.argv[2] ?? 87);
const width = process.argv[3] === undefined ? undefined : Number(process.argv[3]);
assert(Number.isInteger(count) && count >= 1 && count <= 512);
if (width !== undefined) assert(count <= 48 && Number.isInteger(width) && width >= 128 && width <= 3072);
const pages = Array.from({ length: count }, (_, i) => 'p' + i);
const entries = new Map([
  ['book.content', Buffer.from(JSON.stringify({ fileType: 'notebook', pages, pageCount: count }))],
]);
pages.forEach((id, i) => entries.set('book/' + id + '.rm', sheet(i)));
const files = [...entries].map(([path, data]) => ({ path, size: data.length }));
const selection = width ? { action: 'render', width, pages: pages.map((_, i) => i + 1) } : { action: 'pdf' };
const header = Buffer.from(JSON.stringify({ id: 'book', ...selection, binary: true, files }) + '\n');
const renderer = resolve(process.env.RMCSV_TEST_RENDERER ?? 'renderer-dist/render.mjs');
const input = Buffer.concat([header, ...entries.values()]);
const begin = performance.now();
const result = spawnSync(
  process.execPath,
  [
    '--permission',
    '--allow-fs-read=' + dirname(dirname(renderer)),
    '--allow-addons',
    '--disallow-code-generation-from-strings',
    '--max-old-space-size=384',
    renderer,
  ],
  { input, timeout: 95000, maxBuffer: 96 << 20 },
);
const ms = Math.round(performance.now() - begin);
assert.equal(result.status, 0, 'Renderer failed after ' + ms + ' ms ' + (result.error ?? result.stderr));
const binary = result.stdout.subarray(0, 4).toString() === 'RM1 ';
const start = binary ? result.stdout.indexOf(10) + 1 : 0;
const reply = JSON.parse(binary ? result.stdout.subarray(4, start - 1).toString() : result.stdout.toString());
assert.equal(reply.count, count);
assert.deepEqual(reply.warnings, []);
const transport = binary ? 'binary' : 'JSON';
if (width) {
  const { loadImage } = await import('@napi-rs/canvas');
  const lengths = binary ? reply.lengths : reply.images.map((v: string) => Buffer.byteLength(v, 'base64'));
  assert.equal(lengths.length, count);
  let bytes = 0;
  for (const [i, size] of lengths.entries()) {
    const jpeg = binary
      ? result.stdout.subarray(start + bytes, start + bytes + size)
      : Buffer.from(reply.images[i], 'base64');
    const image = await loadImage(jpeg);
    assert(image.width > 0 && image.width <= width && image.width * image.height <= 8_000_000);
    bytes += size;
  }
  if (binary) assert.equal(start + bytes, result.stdout.length);
  console.log({ count, width, ms, bytes, transport });
} else {
  const bytes = binary ? result.stdout.subarray(start) : Buffer.from(reply.pdf, 'base64');
  if (binary) assert.deepEqual(reply.lengths, [bytes.length]);
  assert.equal((await PDFDocument.load(bytes)).getPageCount(), count);
  console.log({ count, ms, bytes: bytes.length, transport });
}
