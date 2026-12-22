// Run after pnpm build:renderer with node --experimental-strip-types --test test/renderer.test.ts
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { test } from 'node:test';
import { createCanvas, loadImage } from '@napi-rs/canvas';
import { PDFDocument, rgb } from 'pdf-lib';

const id = crypto.randomUUID();
const content = Buffer.from(JSON.stringify({ pages: ['sheet', 'blank'], pageCount: 2 }));

// A synthetic v5 page with one black horizontal stroke.
function ink() {
  const bytes = Buffer.alloc(43 + 8 + 24 + 48);
  let offset = bytes.write('reMarkable .lines file, version=5          ');
  const int = (value: number) => {
    offset = bytes.writeUInt32LE(value, offset);
  };
  const float = (value: number) => {
    offset = bytes.writeFloatLE(value, offset);
  };
  [1, 1, 4, 0, 0].forEach(int);
  float(50);
  int(0);
  int(2);
  for (const x of [100, 1200]) [x, 400, 1, 0, 50, 1].forEach(float);
  return bytes;
}

function run(pages: number[], pdf?: Uint8Array) {
  const files = new Map<string, Uint8Array>([
    [id + '.content', content],
    [id + '/sheet.rm', ink()],
  ]);
  if (pdf) files.set(id + '.pdf', pdf);
  const header = { id, pages, files: [...files].map(([path, data]) => ({ path, size: data.length })) };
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
  for (const pages of [[0], [3], [1, 2, 1, 2]]) {
    const result = run(pages);
    assert.equal(result.status, 1);
    assert.equal(result.stdout.length, 0);
  }
});
