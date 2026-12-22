// Run after pnpm build:renderer with node --experimental-strip-types --test test/scans.test.ts
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { dirname, resolve } from 'node:path';
import { test } from 'node:test';
import { createCanvas, loadImage } from '@napi-rs/canvas';
import { PDFDocument, PDFName } from 'pdf-lib';

const renderer = resolve(process.env.RMCSV_TEST_RENDERER ?? 'renderer-dist/render.mjs');

// Synthetic 16x16 scans, each divided into two solid halves. The JBIG2 fixture
// wraps the same Group 4 strip in a single generic region.
const scans = {
  CCITTFaxDecode: 'Mxf////wAQAQ',
  JBIG2Decode:
    'AAAAATAAAQAAABMAAAAQAAAAEAAAAAAAAAAAAAAAAAAAAiYAAQAAABsAAAAQAAAAEAAAAAAAAAAAAAEzF/////ABABAAAAADMQABAAAAAA==',
  JPXDecode:
    'AAAADGpQICANCocKAAAAFGZ0eXBqcDIgAAAAAGpwMiAAAAAtanAyaAAAABZpaGRyAAAAEAAAABAAAwcHAAAAAAAPY29scgEAAAAAABAAAADlanAyY/9P/1EALwAAAAAAEAAAABAAAAAAAAAAAAAAABAAAAAQAAAAAAAAAAAAAwcBAQcBAQcBAf9SAAwAAAABAQQEBAAB/1wAEEBASEhQSEhQSEhQSEhQ/2QAJQABQ3JlYXRlZCBieSBPcGVuSlBFRyB2ZXJzaW9uIDIuNS40/5AACgAAAAAAYQAB/5PPtAgHX8fUBAF/34AQAc+Az8AIAGnPwAgJp4DPwBQI8UtdJc/AFAI5NrFvgM/AJBcsqIk6JhZXrc/AHBfYqogoRD+Ax9oIACFuB/rPwBQiGg8oP//Z',
};

async function renderScan(filter: keyof typeof scans, side = 16) {
  const pdf = await PDFDocument.create();
  const page = pdf.addPage([256, 256]);
  const color = filter === 'JPXDecode';
  const stream = pdf.context.stream(Buffer.from(scans[filter], 'base64'), {
    Type: 'XObject',
    Subtype: 'Image',
    Filter: filter,
    Width: side,
    Height: side,
    ColorSpace: color ? 'DeviceRGB' : 'DeviceGray',
    BitsPerComponent: color ? 8 : 1,
    ...(filter === 'CCITTFaxDecode' ? { DecodeParms: { K: -1, Columns: side, Rows: side } } : {}),
  });
  page.node.setXObject(PDFName.of('Scan'), pdf.context.register(stream));
  page.node.addContentStream(pdf.context.register(pdf.context.stream('q 256 0 0 256 0 0 cm /Scan Do Q')));
  const bytes = await pdf.save();
  const files = [
    { path: 'test.content', size: 2 },
    { path: 'test.pdf', size: bytes.length },
  ];
  const manifest = JSON.stringify({ id: 'test', pages: [1], width: 256, files });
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
      input: Buffer.concat([Buffer.from(manifest + '\n{}'), bytes]),
      timeout: 20_000,
    },
  );
}

for (const filter of ['CCITTFaxDecode', 'JBIG2Decode', 'JPXDecode'] as const) {
  test('renders a ' + filter + ' scan with the packaged offline decoder', async () => {
    const result = await renderScan(filter);
    assert.equal(result.status, 0, result.stderr.toString());
    const rendered = JSON.parse(result.stdout.toString());
    assert.deepEqual(rendered.warnings, []);
    const bytes = Buffer.from(rendered.images[0], 'base64');
    const ctx = createCanvas(256, 256).getContext('2d');
    ctx.drawImage(await loadImage(bytes), 0, 0);
    const pixel = (x: number) => ctx.getImageData(x, 128, 1, 1).data;
    const left = pixel(64),
      right = pixel(192);
    if (filter !== 'JPXDecode') {
      assert(left[0] > 235 && right[0] < 20, 'white and black halves');
    } else {
      assert(left[0] > 235 && left[2] < 20 && right[0] < 20 && right[2] > 235, 'red and blue halves');
    }
  });
}

test('an oversized scan cannot silently become a blank page', async () => {
  const result = await renderScan('CCITTFaxDecode', 4001);
  assert.equal(result.status, 0);
  assert.match(JSON.parse(result.stdout.toString()).warnings.join(' '), /16 megapixels/);
});
