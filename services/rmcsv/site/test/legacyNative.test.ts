import assert from 'node:assert/strict';
import { after, test } from 'node:test';
import { createServer } from 'vite';
import { nativeRenderer } from '../native-renderer.vite.ts';

// Exercise the Node and browser builds of the scene parser without a listener.
const word = (value: number) => {
  const bytes = Buffer.alloc(4);
  bytes.writeUInt32LE(value);
  return bytes;
};
const float = (value: number) => {
  const bytes = Buffer.alloc(4);
  bytes.writeFloatLE(value);
  return bytes;
};
const header = (version: number) => Buffer.from(`reMarkable .lines file, version=${version}          `);
function legacy(version: 3 | 5) {
  function stroke(pen: number, width: number, points: number[][]) {
    return Buffer.concat([
      word(pen),
      word(0),
      word(0),
      float(width),
      ...(version === 5 ? [word(0)] : []),
      word(points.length),
      ...points.flatMap(([x, y, w]) => [x, y, 1, 0, w, 1].map(float)),
    ]);
  }
  return Buffer.concat([
    header(version),
    word(1),
    word(3),
    stroke(4, 1, [
      [104, 400, 8],
      [1404, 400, 8],
    ]),
    stroke(6, 40, [[304, 400, 3]]),
    stroke(8, 1, [
      [504, 390, 1],
      [504, 410, 1],
      [604, 400, 1],
    ]),
  ]);
}

const sub = (tag: number, body: Buffer) =>
  Buffer.concat([Buffer.from(tag < 128 ? [tag] : [tag, 1]), word(body.length), body]);
const block = (kind: number, ...parts: Buffer[]) => {
  const body = Buffer.concat(parts);
  return Buffer.concat([word(body.length), Buffer.from([0, 1, 1, kind]), body]);
};
const item = (parent: number, id: number) =>
  Buffer.from([0x1f, 0, parent, 0x2f, 1, id, 0x3f, 0, 0, 0x4f, 0, 0, 0x54, 0, 0, 0, 0]);
function node(id: number, visible: boolean, counter = 1, author = 1) {
  return block(
    2,
    Buffer.from([0x1f, 0, id]),
    sub(0x2c, Buffer.concat([Buffer.from([0x1f, 1, 1]), sub(0x2c, Buffer.from([0, 1]))])),
    sub(0x3c, Buffer.from([0x1f, author, counter, 0x21, Number(visible)])),
  );
}
const child = (parent: number, id: number) =>
  block(4, item(parent, id), sub(0x6c, Buffer.from([2, 0x2f, 0, id])));

function paper(width: number, height: number, counter: number, author: number) {
  const dimensions = Buffer.alloc(16);
  dimensions.writeDoubleLE(width);
  dimensions.writeDoubleLE(height, 8);
  return block(
    13,
    sub(0x1c, Buffer.from([0x1f, 0, 1, 0x2f, 0, 1])),
    sub(0x8c, Buffer.concat([Buffer.from([0x1f, author, counter]), sub(0x2c, dimensions)])),
  );
}

// A single v6, version-1 float sample outside the normal page. Quantizing
// its width to quarter-unit ticks would change the extended sheet bounds.
function dot(parent: number) {
  const payload = Buffer.concat([
    Buffer.from([3, 0x14]),
    word(17),
    Buffer.from([0x24]),
    word(0),
    Buffer.from([0x38]),
    Buffer.alloc(8),
    Buffer.from([0x44]),
    float(0),
    sub(0x5c, Buffer.concat([1000, 2500, 2, 0, 1.13, 0.7].map(float))),
    Buffer.from([0x6f, 1, 7]),
  ]);
  return block(5, item(parent, 7), sub(0x6c, payload));
}

// A mirrored capture placed directly under the root, without a layer.
function capture() {
  const key = Buffer.alloc(16, 12);
  const name = sub(0x2c, Buffer.from([8, 1, ...Buffer.from('scan.png')]));
  const record = sub(0x0c, Buffer.concat([key, sub(0x1c, name)]));
  const names = block(14, sub(0x1c, Buffer.concat([Buffer.from([1]), record])));
  const points = [-200, 300, 1, 0, 200, 300, 0, 0, 200, 600, 0, 1, -200, 600, 1, 1];
  const quad = sub(0x3c, Buffer.concat([Buffer.from([16]), ...points.map(float)]));
  const value = sub(0x6c, Buffer.concat([Buffer.from([7]), sub(0x1c, sub(0x2c, key)), quad]));
  return Buffer.concat([names, block(15, item(1, 4), value)]);
}

function glyph(rgba?: number) {
  const box = Buffer.alloc(32);
  [0, 120, 350, 45].forEach((n, i) => box.writeDoubleLE(n, i * 8));
  const value = Buffer.concat([
    Buffer.from([1, 0x44]),
    word(3), // yellow
    sub(0x5c, Buffer.from([0, 1])),
    sub(0x6c, Buffer.concat([Buffer.from([1]), box])),
    ...(rgba === undefined ? [] : [Buffer.from([0xa4, 1]), word(rgba)]),
  ]);
  return Buffer.concat([header(6), block(3, item(1, 8), sub(0x6c, value))]);
}

for (const browser of [false, true]) {
  const vite = await createServer({
    configFile: false,
    server: { middlewareMode: true, watch: null, ws: false },
    optimizeDeps: { noDiscovery: true },
    ssr: browser ? { noExternal: ['remarkable-rm'] } : {},
    plugins: browser ? [nativeRenderer()] : [],
  });
  after(() => vite.close());
  const { nativeArtwork } = await vite.ssrLoadModule('/src/render/nativeInk.ts');
  const target = browser ? 'browser' : 'MCP';

  for (const version of [3, 5] as const) {
    test(`${target} v${version} rotates upright pen and erase samples on landscape sheets`, async () => {
      const data = legacy(version);
      const landscape = await nativeArtwork(data, undefined, undefined, false, true);
      assert.deepEqual([landscape.width, landscape.height], [1872, 1404]);
      assert.match(landscape.drawing, /points="400 1300 400 0"/);
      assert.match(landscape.drawing, /<circle cx="400" cy="1100" r="20" fill="black"/);
      assert.match(landscape.drawing, /points="390,900 410,900 400,800"/);
      const portrait = await nativeArtwork(data);
      assert.match(portrait.drawing, /points="104 400 1404 400"/);
      assert.match(portrait.drawing, /stroke-width="8"/);
    });

    test(`${target} v${version} fits ink and erasers to a PDF at the original screen scale`, async () => {
      // At 936 × 800 a landscape screen has twice the page width. The
      // height determines the fit, with the remaining space on the right.
      const art = await nativeArtwork(legacy(version), 936, 800, true, true);
      const scale = 800 / 1404;
      assert.deepEqual([art.width, art.height], [936, 800]);
      assert.match(art.drawing, /points="227\.92 740\.74 227\.92 0"/);
      assert.match(art.drawing, /stroke-width="4\.56"/);
      const tap = /<circle cx="([^"]+)" cy="([^"]+)" r="([^"]+)"/.exec(art.drawing);
      assert(tap);
      for (const [i, v] of [400, 1100, 20].entries())
        assert(Math.abs(Number(tap[i + 1]) - v * scale) < 0.001);
      const edge = await nativeArtwork(legacy(version), 612 / 0.317180616, 792 / 0.317180616, true);
      assert.equal(edge.width, 612 / 0.317180616);
    });
  }

  test(`${target} v6 keeps root ink, float widths and original paper height`, async () => {
    const art = await nativeArtwork(Buffer.concat([header(6), dot(1)]));
    assert(art.hasMarks);
    assert.equal(art.baseHeight, 1872);
    assert(Math.abs(art.width - 2001.13) < 0.001);
    assert(Math.abs(art.height - 2547.565) < 0.001);
  });

  test(`${target} v6 includes a mirrored root capture only when visible`, async () => {
    const art = await nativeArtwork(Buffer.concat([header(6), capture()]));
    assert.deepEqual(art.images, ['scan.png']);
    assert.match(art.drawing, /href="#asset-0" transform="matrix\(-400 0 0 300 200 300\)"/);
    const hidden = await nativeArtwork(Buffer.concat([header(6), node(1, false), capture()]));
    assert.deepEqual(hidden.images, []);
    assert.equal(hidden.hasMarks, false);
  });

  test(`${target} v6 glyph highlights use the native palette and fixed opacity`, async () => {
    const named = await nativeArtwork(glyph());
    assert.match(named.drawing, /fill="#fade29" fill-opacity="0\.4"/);
    assert.doesNotMatch(named.drawing, /darken/);
    for (const rgba of [0x0012a6d9, 0x6012a6d9, 0xff12a6d9]) {
      const custom = await nativeArtwork(glyph(rgba));
      assert.match(custom.drawing, /fill="rgb\(18,166,217\)" fill-opacity="0\.4"/);
      assert.doesNotMatch(custom.drawing, /darken/);
    }
  });

  test(`${target} v6 hidden groups exclude nested ink from the drawing and sheet size`, async () => {
    for (const hidden of [0, 1, 2, 3]) {
      const data = Buffer.concat([
        header(6),
        node(1, hidden !== 1),
        node(2, hidden !== 2),
        node(3, hidden !== 3),
        child(1, 2),
        child(2, 3),
        dot(3),
      ]);
      const art = await nativeArtwork(data);
      assert.equal(art.hasMarks, !hidden);
      if (hidden) {
        assert.doesNotMatch(art.drawing, /<circle/);
        assert.deepEqual([art.width, art.height], [1404, 1872]);
      }
    }
  });

  test(`${target} v6 resolves out-of-order visibility updates by counter and author`, async () => {
    const visible = async (...updates: Buffer[]) => {
      const data = Buffer.concat([header(6), ...updates, child(1, 2), dot(2)]);
      return (await nativeArtwork(data)).hasMarks;
    };
    assert.equal(await visible(node(2, false, 3), node(2, true, 2, 9)), false);
    assert.equal(await visible(node(2, true, 3, 2), node(2, false, 3, 1)), true);
    assert.equal(await visible(node(2, false), node(2, false)), false);
    await assert.rejects(visible(node(2, true), node(2, false)), /visibility/);
    await assert.rejects(visible(node(2, false), node(2, true)), /visibility/);
  });

  test(`${target} v6 merges paper dimensions by counter and author`, async () => {
    const current = paper(1575.5, 2100.5, 11, 2);
    const older = paper(1872, 1404, 7, 9);
    const sameCounter = paper(1404, 1872, 11, 1);
    const plain = block(13, sub(0x5c, Buffer.concat([word(1404), word(1872)])));
    for (const records of [
      [current, older, sameCounter, plain],
      [plain, sameCounter, older, current],
      [older, current, sameCounter],
    ]) {
      const art = await nativeArtwork(Buffer.concat([header(6), ...records]));
      assert.deepEqual([art.width, art.height], [1575.5, 2100.5]);
      assert.deepEqual(art.warnings, []);
    }
  });

  test(`${target} v6 hides both backgrounds if scene visibility is unreadable`, async () => {
    const damaged = block(13, sub(0x2c, Buffer.from([0x21, 2])));
    const shown = block(13, sub(0x2c, Buffer.from([0x21, 1])), sub(0x3c, Buffer.from([0x21, 1])));
    const art = await nativeArtwork(Buffer.concat([header(6), damaged, shown, dot(1)]));
    assert.equal(art.backgroundVisible, false);
    assert.equal(art.documentVisible, false);
    assert.match(art.warnings.join(' '), /visibility/);
    assert.equal(art.hasMarks, true);
  });
}
