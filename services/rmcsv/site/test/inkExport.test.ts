// Run after pnpm build:renderer. Compare the CLI's JPEGs with its PDF rendered by PDF.js.
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { dirname, resolve } from 'node:path';
import { test } from 'node:test';
import { createCanvas, loadImage } from '@napi-rs/canvas';
import { PDFDocument, PDFName, rgb } from 'pdf-lib';
import { getDocument, OPS } from 'pdfjs-dist/legacy/build/pdf.mjs';

const word = (n: number) => [n & 255, (n >>> 8) & 255, (n >>> 16) & 255, n >>> 24];
const float = (n: number) => {
  const data = Buffer.alloc(4);
  data.writeFloatLE(n);
  return [...data];
};
const sub = (tag: number, data: number[]) => [tag, ...word(data.length), ...data];
const block = (kind: number, data: number[]) => Buffer.from([...word(data.length), 0, 1, 1, kind, ...data]);

// A v6 scene with ordered root items. Float samples are in paper units,
// with the origin at the top centre of a 1404 x 1872 sheet.
type Stroke = [tool: number, color: number, width: number, points: number[][], rgba?: number];
function scene(...items: (Stroke | 'capture')[]) {
  const parts = [Buffer.from('reMarkable .lines file, version=6          ')];
  for (const [i, item] of items.entries()) {
    const header = [0x1f, 0, 1, 0x2f, 1, i + 1, 0x3f, i ? 1 : 0, i, 0x4f, 0, 0, 0x54, ...word(0)];
    if (item === 'capture') {
      const key = Array(16).fill(23);
      const name = sub(0x1c, sub(0x2c, [8, 1, ...Buffer.from('scan.png')]));
      parts.push(block(14, sub(0x1c, [1, ...sub(0x0c, [...key, ...name])])));
      const quad = [-402, 300, 0, 0, 398, 300, 1, 0, 398, 900, 1, 1, -402, 900, 0, 1];
      const image = [7, ...sub(0x1c, sub(0x2c, key)), ...sub(0x3c, [16, ...quad.flatMap(float)])];
      parts.push(block(15, [...header, ...sub(0x6c, image)]));
      continue;
    }
    const [tool, color, width, points, rgba] = item;
    const samples = points.flatMap(([x, y, w = width, pressure = 1]) =>
      [x - 702, y, 1, 0, w, pressure].flatMap(float),
    );
    const pen = [3, 0x14, ...word(tool), 0x24, ...word(color), 0x38, ...Array(8).fill(0), 0x44, ...float(0)];
    const stroke = [...pen, ...sub(0x5c, samples), 0x6f, 1, i + 1];
    if (rgba !== undefined) stroke.push(0x84, 1, ...word(rgba));
    parts.push(block(5, [...header, ...sub(0x6c, stroke)]));
  }
  return Buffer.concat(parts);
}

const pages = [4, 1, 3];
async function fixture() {
  const doc = await PDFDocument.create();
  const sheets = ['erase', 'skipped', 'markers', 'photo'];
  for (const sheet of sheets) {
    const page = doc.addPage([1404 * 0.317180616, 1872 * 0.317180616]);
    if (sheet === 'erase') page.drawRectangle({ ...page.getSize(), color: rgb(0.76, 0.9, 1) });
    page.drawText('Source ' + sheet, { x: 30, y: 30 });
  }
  const image = createCanvas(32, 24).getContext('2d');
  image.fillStyle = '#19c29a';
  image.fillRect(0, 0, 32, 24);
  image.fillStyle = '#ffc154';
  image.fillRect(0, 0, 32, 6);
  const line = (y: number, from = 120, to = 1280) => [
    [from, y],
    [to, y],
  ];
  const across = (x: number) => [
    [x, 300],
    [x, 900],
  ];
  return {
    'book.content': Buffer.from(JSON.stringify({ fileType: 'pdf', pages: sheets })),
    'book.pdf': await doc.save(),
    'book/scan.png': image.canvas.toBuffer('image/png'),
    'book/photo.rm': scene(
      [17, 7, 100, line(600)],
      'capture',
      [6, 0, 130, [[900, 600]]],
      [17, 6, 80, across(700)],
    ),
    'book/erase.rm': scene(
      [17, 0, 120, line(600)],
      [17, 7, 100, [[300, 1000]]],
      [17, 7, 100, [[440, 1000]]],
      [6, 0, 160, [[300, 1000]]],
      [6, 0, 180, [...across(750), [750, 300]]],
      [17, 6, 40, line(600, 700, 1060)],
    ),
    'book/markers.rm': scene(
      [17, 0, 80, across(300)],
      [18, 3, 160, line(600)],
      [18, 5, 120, across(650)],
      [17, 6, 80, across(970)],
      [18, 3, 100, line(1200), 0x804080c0],
    ),
  };
}

function run(
  data: Record<string, Uint8Array>,
  action: 'render' | 'pdf',
  warnings: string[] = [],
  selected = pages,
  count = 4,
) {
  const renderer = resolve(process.env.RMCSV_TEST_RENDERER ?? 'renderer-dist/render.mjs');
  const files = Object.entries(data).map(([path, bytes]) => ({ path, size: bytes.length }));
  const header = JSON.stringify({ id: 'book', files, pages: selected, action, width: 702 });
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
    { input: Buffer.concat([Buffer.from(header + '\n'), ...Object.values(data)]), timeout: 20_000 },
  );
  assert.equal(result.status, 0, result.stderr.toString());
  const output = JSON.parse(result.stdout.toString());
  assert.equal(output.count, count);
  assert.deepEqual(output.warnings, warnings);
  return output;
}

test('notebook pages 59–65 keep vector handwriting under blue highlighter on normal and extended sheets', async () => {
  const ids = Array.from({ length: 87 }, (_, i) => 'sheet-' + (i + 1));
  const selected = [59, 60, 61, 62, 63, 64, 65];
  const rows = [480, 2160, 760, 2400, 1040, 2640, 1320];
  // Desktop rounds to whole points and adds 47 paper units below extended ink.
  const heights = [594, 722, 594, 798, 594, 874, 594];
  const data: Record<string, Uint8Array> = {
    'book.content': Buffer.from(JSON.stringify({ fileType: 'notebook', pages: ids })),
  };
  for (const [i, number] of selected.entries()) {
    const y = rows[i];
    const writing = Array.from({ length: 61 }, (_, j) => [
      240 + j * 12,
      y + 40 * Math.sin((j * Math.PI) / 6),
    ]);
    const highlight = [
      [100, y],
      [1280, y],
    ];
    data['book/' + ids[number - 1] + '.rm'] = scene([17, 0, 28, writing], [18, 14, 140, highlight]);
  }
  const previews = run(data, 'render', [], selected, ids.length).images;
  const bytes = Buffer.from(run(data, 'pdf', [], selected, ids.length).pdf, 'base64');
  const task = getDocument({ data: Uint8Array.from(bytes), verbosity: 0 });
  try {
    const pdf = await task.promise;
    assert.equal(pdf.numPages, selected.length);
    assert.equal(previews.length, selected.length);
    for (const [i, number] of selected.entries()) {
      const page = await pdf.getPage(i + 1);
      assert.deepEqual(page.view, [0, 0, 445, heights[i]]);
      const ops = await page.getOperatorList();
      assert(ops.fnArray.includes(OPS.paintFormXObjectBegin));
      assert(!ops.fnArray.includes(OPS.paintImageXObject));
      const viewport = page.getViewport({ scale: 702 / 445 });
      const canvas = createCanvas(702, Math.round(viewport.height));
      await page.render({ canvas: canvas as unknown as HTMLCanvasElement, viewport }).promise;
      const preview = createCanvas(702, canvas.height).getContext('2d');
      preview.drawImage(await loadImage(Buffer.from(previews[i], 'base64')), 0, 0);
      for (const ctx of [preview, canvas.getContext('2d')]) {
        const pixel = (x: number) => ctx.getImageData(x / 2, rows[i] / 2, 1, 1).data;
        const blue = pixel(1100);
        assert(
          [190, 234, 254].every((v, c) => Math.abs(v - blue[c]) < 10),
          `page ${number} blue: ${blue}`,
        );
        const ink = pixel(600);
        assert(
          ink.slice(0, 3).every((v) => v < 15),
          `page ${number} ink: ${ink}`,
        );
      }
    }
  } finally {
    await task.destroy();
  }
});

test('fineliner and highlighter sample averages round like the native PDF', async () => {
  const data = await fixture();
  data['book/markers.rm'] = scene(
    [
      17,
      0,
      3.5,
      [
        [160, 320],
        [1060, 320, 3.75],
      ],
    ],
    [
      17,
      6,
      3.25,
      [
        [160, 490],
        [1060, 490, 3.5],
      ],
    ],
    [
      18,
      3,
      49,
      [
        [160, 490],
        [1060, 490, 49.25],
      ],
    ],
    // 3.325 is slightly above the midpoint as a binary float.
    [17, 0, 3.25, Array.from({ length: 10 }, (_, i) => [160 + 100 * i, 700, i < 3 ? 3.5 : 3.25])],
  );
  const bytes = Buffer.from(run(data, 'pdf', [], [3]).pdf, 'base64');
  const task = getDocument({ data: Uint8Array.from(bytes), verbosity: 0 });
  try {
    const page = await (await task.promise).getPage(1);
    const ops = await page.getOperatorList();
    const widths = ops.fnArray.flatMap((op, i) => (op === OPS.setLineWidth ? [ops.argsArray[i][0]] : []));
    assert.deepEqual(widths, [3.62, 3.38, 49.12, 3.33]);
  } finally {
    await task.destroy();
  }
});

test('selected v6 sheets preserve capture order, selective erasing, darken blending and source text', async () => {
  const data = await fixture();
  const previews = run(data, 'render').images;
  const bytes = Buffer.from(run(data, 'pdf').pdf, 'base64');
  const task = getDocument({
    data: Uint8Array.from(bytes),
    useSystemFonts: false,
    useWorkerFetch: false,
    verbosity: 0,
  });
  try {
    const pdf = await task.promise;
    assert.equal(pdf.numPages, pages.length);
    assert.equal(previews.length, pages.length);
    for (const [index, sheet] of ['photo', 'erase', 'markers'].entries()) {
      const page = await pdf.getPage(index + 1);
      const text = await page.getTextContent();
      assert.equal(text.items.map((item) => ('str' in item ? item.str : '')).join(''), 'Source ' + sheet);
      const ops = await page.getOperatorList();
      assert(ops.fnArray.includes(OPS.paintFormXObjectBegin));
      // Only the original 32 x 24 capture may be raster, never the overlaid ink.
      const images = ops.fnArray.flatMap((op, i) =>
        op === OPS.paintImageXObject ? [ops.argsArray[i].slice(1, 3)] : [],
      );
      assert.deepEqual(images, sheet === 'photo' ? [[32, 24]] : []);
      const viewport = page.getViewport({ scale: 702 / page.getViewport({ scale: 1 }).width });
      const canvas = createCanvas(702, 936);
      await page.render({ canvas: canvas as unknown as HTMLCanvasElement, viewport }).promise;
      const preview = createCanvas(702, 936).getContext('2d');
      preview.drawImage(await loadImage(Buffer.from(previews[index], 'base64')), 0, 0);
      for (const [kind, ctx] of [
        ['JPEG', preview],
        ['PDF', canvas.getContext('2d')],
      ] as const) {
        const pixel = (x: number, y: number, expected: number[]) => {
          const actual = ctx.getImageData(x / 2, y / 2, 1, 1).data;
          assert(
            expected.every((v, i) => Math.abs(v - actual[i]) <= 10),
            `${kind} ${sheet} at ${x},${y} expected ${expected} got ${actual}`,
          );
        };
        if (sheet === 'photo') {
          pixel(180, 600, [194, 49, 50]);
          pixel(500, 380, [255, 193, 84]);
          pixel(500, 600, [25, 194, 154]);
          pixel(700, 600, [48, 74, 224]);
          pixel(900, 600, [255, 255, 255]);
        } else if (sheet === 'erase') {
          pixel(300, 1000, [194, 230, 255]);
          pixel(440, 1000, [194, 49, 50]);
          pixel(440, 600, [0, 0, 0]);
          pixel(750, 560, [194, 230, 255]);
          pixel(750, 600, [48, 74, 224]);
        } else {
          pixel(300, 600, [0, 0, 0]);
          pixel(460, 600, [254, 253, 96]);
          pixel(650, 600, [254, 85, 96]);
          pixel(970, 600, [48, 74, 224]);
          pixel(650, 1200, [159, 191, 223]);
        }
      }
    }
  } finally {
    await task.destroy();
  }
});

test('ballpoint preview preserves textured ink, pressure, opacity and the eraser boundary', async () => {
  const data = await fixture();
  const line = (y: number, pressure: number) => [
    [140, y, 48, pressure],
    [1264, y, 48, pressure],
  ];
  data['book/markers.rm'] = scene(
    [15, 6, 48, line(180, 1)],
    [15, 6, 48, line(380, 0.05)],
    [
      15,
      0,
      48,
      [
        [140, 600, 12],
        [1264, 600, 92],
      ],
      0x804080c0,
    ],
    [6, 0, 168, [[702, 180]]],
    [
      18,
      3,
      82,
      [
        [900, 100],
        [900, 250],
      ],
    ],
  );
  const image = await loadImage(Buffer.from(run(data, 'render', [], [3]).images[0], 'base64'));
  const ctx = createCanvas(702, 936).getContext('2d');
  ctx.drawImage(image, 0, 0);
  function sample(x: number, y: number) {
    return Array.from(ctx.getImageData(x / 2, y / 2, 1, 1).data.subarray(0, 3));
  }
  const color = (x: number, y: number, expected: number[]) => {
    const rgb = sample(x, y);
    assert(
      expected.every((n, i) => Math.abs(n - rgb[i]) < 12),
      `${x}, ${y} got ${rgb}`,
    );
  };
  color(400, 180, [48, 74, 224]);
  color(702, 180, [255, 255, 255]);
  color(900, 180, [48, 74, 96]);
  color(220, 624, [255, 255, 255]);
  color(1160, 624, [159, 191, 223]);
  const lowPressure = ctx.getImageData(120, 184, 400, 12).data;
  let red = 0;
  for (let i = 0; i < lowPressure.length; i += 4) red += lowPressure[i];
  const mean = red / (lowPressure.length / 4);
  assert(mean > 65 && mean < 215, `missing ballpoint texture, mean red ${mean}`);
});

test('a smooth long eraser stays vector and a highlighter preserves source ink', async () => {
  const data = await fixture();
  const doc = await PDFDocument.load(data['book.pdf']);
  const page = doc.getPage(2);
  const unit = page.getWidth() / 1404;
  page.drawRectangle({
    x: 300 * unit,
    y: (1872 - 680) * unit,
    width: 150 * unit,
    height: 160 * unit,
    color: rgb(0, 0, 0),
  });
  data['book.pdf'] = await doc.save();
  // More input samples than the per-sheet clip budget, but a smooth path.
  const path = Array.from({ length: 1080 }, (_, i) => [100 + i, 1310 + 25 * Math.sin(i / 50)]);
  data['book/markers.rm'] = scene(
    [
      17,
      6,
      60,
      [
        [120, 1310],
        [1210, 1310],
      ],
    ],
    [6, 0, 70, path],
    [
      18,
      3,
      150,
      [
        [140, 600],
        [1260, 600],
      ],
    ],
  );
  const reply = run(data, 'pdf', [], [3]);
  const task = getDocument({ data: Uint8Array.from(Buffer.from(reply.pdf, 'base64')), verbosity: 0 });
  try {
    const output = await (await task.promise).getPage(1);
    const ops = await output.getOperatorList();
    assert(!ops.fnArray.includes(OPS.paintImageXObject));
    const text = await output.getTextContent();
    assert.equal(text.items.map((item) => ('str' in item ? item.str : '')).join(''), 'Source markers');
    const canvas = createCanvas(702, 936);
    await output.render({
      canvas: canvas as unknown as HTMLCanvasElement,
      viewport: output.getViewport({ scale: 702 / output.getViewport({ scale: 1 }).width }),
    }).promise;
    const sample = (x: number) =>
      Array.from(canvas.getContext('2d').getImageData(x, 300, 1, 1).data.slice(0, 3));
    assert.deepEqual(sample(180), [0, 0, 0]);
    assert.deepEqual(sample(360), [254, 253, 96]);
  } finally {
    await task.destroy();
  }
});

test('splitting the paper from the ink keeps a white backdrop for overlapping highlighters', async () => {
  const ink = scene(
    [
      18,
      8,
      100,
      [
        [300, 300],
        [300, 1200],
      ],
    ],
    [
      18,
      5,
      100,
      [
        [80, 900],
        [1300, 900],
      ],
    ],
  );
  const reply = run(
    {
      'book.content': Buffer.from(
        JSON.stringify({ fileType: 'notebook', pages: ['plain', 'dots', 'c', 'd'] }),
      ),
      'book.pagedata': Buffer.from('Blank\nP Dots S\nBlank\nBlank\n'),
      'book/plain.rm': ink,
      'book/dots.rm': ink,
    },
    'pdf',
    [],
    [1, 2],
  );
  const task = getDocument({ data: Uint8Array.from(Buffer.from(reply.pdf, 'base64')), verbosity: 0 });
  try {
    const output = await task.promise;
    const crossings = [];
    for (const number of [1, 2]) {
      const page = await output.getPage(number);
      const ops = await page.getOperatorList();
      assert(!ops.fnArray.includes(OPS.paintImageXObject));
      const canvas = createCanvas(702, 936);
      await page.render({
        canvas: canvas as unknown as HTMLCanvasElement,
        viewport: page.getViewport({ scale: 702 / page.getViewport({ scale: 1 }).width }),
      }).promise;
      crossings.push(Array.from(canvas.getContext('2d').getImageData(150, 450, 1, 1).data.slice(0, 3)));
    }
    assert.equal(crossings[0][1], 85);
    assert.deepEqual(crossings[1], crossings[0]);
  } finally {
    await task.destroy();
  }
});

test('a distant area erase leaves translucent ink and highlights in drawing order', async () => {
  const data = await fixture();
  const doc = await PDFDocument.load(data['book.pdf']);
  const source = doc.getPage(2);
  source.drawRectangle({ ...source.getSize(), color: rgb(0.2, 0.7, 0.9) });
  data['book.pdf'] = await doc.save();
  const pen = (x: number): Stroke => [
    17,
    0,
    90,
    [
      [x, 300],
      [x, 900],
    ],
    0x80000000,
  ];
  const strokes: Stroke[] = [
    pen(400),
    [
      18,
      8,
      100,
      [
        [640, 310],
        [640, 880],
      ],
    ],
    [
      18,
      3,
      150,
      [
        [80, 600],
        [1300, 600],
      ],
    ],
    pen(900),
  ];
  async function samples(cuts: Stroke[], warnings: string[]) {
    data['book/markers.rm'] = scene(...strokes, ...cuts);
    const reply = run(data, 'pdf', warnings, [3]);
    const task = getDocument({ data: Uint8Array.from(Buffer.from(reply.pdf, 'base64')), verbosity: 0 });
    try {
      const page = await (await task.promise).getPage(1);
      const canvas = createCanvas(702, 936);
      await page.render({
        canvas: canvas as unknown as HTMLCanvasElement,
        viewport: page.getViewport({ scale: 702 / page.getViewport({ scale: 1 }).width }),
      }).promise;
      return [
        [200, 225],
        [200, 300],
        [320, 300],
        [450, 300],
        [450, 410],
      ].map(([x, y]) => Array.from(canvas.getContext('2d').getImageData(x, y, 1, 1).data.slice(0, 3)));
    } finally {
      await task.destroy();
    }
  }
  const vector = await samples([], []);
  const loop = [
    [100, 1200],
    [200, 1200],
    [200, 1300],
    [100, 1300],
  ];
  const raster = await samples(
    [[8, 0, 80, [...loop, ...loop]]],
    ['Complex page artwork is rasterized in this PDF.'],
  );
  // A translucent black pen darkens the blue channel of the yellow
  // marker only when it was drawn after that marker.
  assert.equal(vector[1][2], 96);
  assert.equal(vector[2][2], 96);
  assert.ok(vector[2][1] < 140);
  assert.equal(vector[3][2], 48);
  for (const [i, rgb] of raster.entries()) {
    assert.ok(
      rgb.every((v, c) => Math.abs(v - vector[i][c]) <= 1),
      `Sample ${i} got ${rgb}, expected ${vector[i]}`,
    );
  }
});

test('many alternating raster highlights use a bounded fallback with a warning', async () => {
  const data = await fixture();
  const loop = [
    [100, 1200],
    [200, 1200],
    [200, 1300],
    [100, 1300],
  ];
  const strokes = Array.from({ length: 32 }, (_, i): Stroke => [
    i % 2 ? 18 : 17,
    i % 2 ? 3 : 6,
    20,
    [
      [100, 50 + i * 30],
      [1200, 50 + i * 30],
    ],
  ]);
  data['book/markers.rm'] = scene(...strokes, [8, 0, 80, [...loop, ...loop]]);
  const reply = run(
    data,
    'pdf',
    [
      'Complex page artwork is rasterized in this PDF.',
      'Overlapping translucent marks may differ on this complex PDF page.',
    ],
    [3],
  );
  const task = getDocument({ data: Uint8Array.from(Buffer.from(reply.pdf, 'base64')), verbosity: 0 });
  try {
    const page = await (await task.promise).getPage(1);
    const operators = await page.getOperatorList();
    assert.equal(operators.fnArray.filter((op) => op === OPS.paintImageXObject).length, 2);
  } finally {
    await task.destroy();
  }
});

test('a winding area eraser and markers preserve the original, even above the scan preview limit', async () => {
  const data = await fixture();
  const doc = await PDFDocument.load(data['book.pdf']);
  const page = doc.getPage(2);
  // A black scan over the left third of the page. PDF.js skips this
  // in bounded previews, but an export must keep the original bytes.
  const side = 4001;
  const scan = doc.context.flateStream(new Uint8Array(Math.ceil(side / 8) * side), {
    Type: 'XObject',
    Subtype: 'Image',
    Width: side,
    Height: side,
    ColorSpace: 'DeviceGray',
    BitsPerComponent: 1,
  });
  page.node.setXObject(PDFName.of('Scan'), doc.context.register(scan));
  page.node.addContentStream(
    doc.context.register(
      doc.context.stream('q ' + page.getWidth() / 3 + ' 0 0 ' + page.getHeight() + ' 0 0 cm /Scan Do Q'),
    ),
  );
  data['book.pdf'] = await doc.save();
  const across = (y: number) => [
    [80, y],
    [1300, y],
  ];
  // Both loops wind in the same direction. An even-odd inverse clip
  // would restore the black pen in the middle of the inner rectangle.
  const loop = (l: number, t: number, r: number, b: number) => [
    [l, t],
    [r, t],
    [r, b],
    [l, b],
    [l, t],
  ];
  data['book/markers.rm'] = scene(
    [17, 0, 90, across(600)],
    [8, 0, 80, [...loop(300, 400, 1100, 800), ...loop(440, 450, 960, 750), [300, 400]]],
    [18, 3, 150, across(1100)],
    [
      17,
      6,
      90,
      [
        [300, 950],
        [300, 1300],
      ],
    ],
  );
  const reply = run(data, 'pdf', ['Complex page artwork is rasterized in this PDF.'], [3]);
  const task = getDocument({ data: Uint8Array.from(Buffer.from(reply.pdf, 'base64')), verbosity: 0 });
  try {
    const output = await (await task.promise).getPage(1);
    const text = await output.getTextContent();
    assert.equal(text.items.map((item) => ('str' in item ? item.str : '')).join(''), 'Source markers');
    const canvas = createCanvas(702, 936);
    await output.render({
      canvas: canvas as unknown as HTMLCanvasElement,
      viewport: output.getViewport({ scale: 702 / output.getViewport({ scale: 1 }).width }),
    }).promise;
    const sample = (x: number, y: number) =>
      Array.from(
        canvas
          .getContext('2d')
          .getImageData(x / 2, y / 2, 1, 1)
          .data.slice(0, 3),
      );
    assert.deepEqual(sample(200, 200), [0, 0, 0]);
    assert.deepEqual(sample(700, 600), [255, 255, 255]);
    assert.deepEqual(sample(1200, 600), [0, 0, 0]);
    assert.deepEqual(sample(180, 1100), [0, 0, 0]);
    assert.deepEqual(sample(300, 1100), [48, 74, 224]);
    assert.deepEqual(sample(800, 1100), [254, 253, 96]);
    const ops = await output.getOperatorList();
    const images = ops.fnArray.flatMap((op, i) =>
      op === OPS.paintImageXObject ? [ops.argsArray[i].slice(1, 3)] : [],
    );
    assert.deepEqual(images[0], [side, side]);
    assert.equal(images.length, 4); // scan, erased pen, highlighter, pen above the highlighter
    for (const [w, h] of images.slice(1)) assert(w < 2400 && h < 1600, 'sparse overlays should be cropped');
  } finally {
    await task.destroy();
  }
});

test('a WebP capture keeps its original pixel dimensions and vector overlay', async () => {
  const data = await fixture();
  const image = createCanvas(32, 24);
  image.getContext('2d').drawImage(await loadImage(data['book/scan.png']), 0, 0);
  // Decode by verified signature, even when the file name has a stale extension.
  data['book/scan.png'] = image.toBuffer('image/webp', 95);
  const reply = run(data, 'pdf', [], [4]);
  const task = getDocument({ data: Uint8Array.from(Buffer.from(reply.pdf, 'base64')), verbosity: 0 });
  try {
    const page = await (await task.promise).getPage(1);
    const ops = await page.getOperatorList();
    assert(ops.fnArray.includes(OPS.paintFormXObjectBegin));
    const images = ops.fnArray.flatMap((op, i) =>
      op === OPS.paintImageXObject ? [ops.argsArray[i].slice(1, 3)] : [],
    );
    assert.deepEqual(images, [[32, 24]]);
  } finally {
    await task.destroy();
  }
});
