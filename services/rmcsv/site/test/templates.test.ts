// Run from site/ with node --experimental-strip-types --test test/templates.test.ts
import assert from 'node:assert/strict';
import { after, test } from 'node:test';
import { createServer } from 'vite';
import { PDFDocument, type PDFFont, type StandardFonts } from 'pdf-lib';
import templates from '../src/render/templates.json' with { type: 'json' };

const vite = await createServer({
  configFile: false,
  server: { middlewareMode: true, watch: null, ws: false },
  optimizeDeps: { noDiscovery: true },
});
after(() => vite.close());
const { DocumentTemplates } = (await vite.ssrLoadModule(
  '/src/render/templates.ts',
)) as typeof import('../src/render/templates');
const stock = new DocumentTemplates([], async () => assert.fail('Unexpected file read'));
const signal = new AbortController().signal;

test('each stock paper exports as vectors, including weekly labels', async () => {
  const { vectorArtwork } = await vite.ssrLoadModule('/src/export/vectorPage.ts');
  const doc = await PDFDocument.create();
  const fonts = new Map<StandardFonts, PDFFont>();
  const font = (name: StandardFonts) => {
    if (!fonts.has(name)) fonts.set(name, doc.embedStandardFont(name));
    return fonts.get(name)!;
  };
  for (const name of Object.keys(templates).filter((key) => key !== '_notice')) {
    const pattern = await stock.render(name, 1404, 1872, signal);
    const form = vectorArtwork('<svg viewBox="0 0 1404 1872">' + pattern + '</svg>', font);
    assert(form, name);
    assert.equal(form.images.size, 0);
    if (pattern.includes('<text')) assert.match(form.stream, /\bTj ET\b/, name);
  }
});

test('all desktop papers render with the native counts of marks and dashed rules', async () => {
  // Reference values from rmapi-rs 0.1.3 Paper::ALL with PageSize::scrolled.
  const names = Object.keys(templates).filter((key) => key !== '_notice');
  assert.equal(names.length, 73);
  for (const [width, baseHeight, height, marks, dashed] of [
    [1404, 1872, 1872, 16850, 144],
    [1872, 1404, 1404, 16512, 108],
    [1404, 1872, 4701, 39153, 336],
    [1872, 1404, 3793, 40800, 276],
    [954, 1696, 1696, 11567, 132],
  ]) {
    let count = 0,
      labels = 0,
      rules = 0;
    for (const name of names) {
      const svg = await stock.render(name, width, height, signal, baseHeight);
      assert.equal(svg.length === 0, name === 'Blank', name);
      count += svg.match(/<(?:path|text) /g)?.length ?? 0;
      labels += svg.match(/<text /g)?.length ?? 0;
      rules += svg.match(/stroke-dasharray=/g)?.length ?? 0;
    }
    assert.deepEqual([count, labels, rules], [marks, 60, dashed]);
  }
});

test('scrolled pages extend the rules without moving the margin or changing the screen width', async () => {
  const portrait = await stock.render('P Margin medium', 1404, 4701, signal, 1872);
  assert.match(portrait, /d="M -234 177.8 L 1638 177.8"/);
  assert.match(portrait, /d="M 244 4643.3 L 244 4722"/);
  const landscape = await stock.render('  ls   MARGIN small ', 1872, 3793, signal, 1404);
  assert.match(landscape, /d="M 0 154 L 1872 154"/);
  assert.match(landscape, /d="M 243 3744 L 243 3796"/);
  const differentScreen = await stock.render('  ls   MARGIN small ', 1872, 3793, signal, 2240);
  assert.match(differentScreen, /d="M 59 3744 L 59 3796"/);
  const college = await stock.render('P US College', 1404, 4701, signal, 1872);
  assert.match(college, /d="M 230 4650 L 230 4711 M 240 4650 L 240 4711"/);
});

test('the shared sheet uses native dimensions for templates and honors background visibility', async () => {
  const { composeArtwork } = await vite.ssrLoadModule('/src/render/artwork.ts');
  const native = {
    width: 1404,
    height: 4701,
    baseHeight: 1872,
    backgroundVisible: true,
    documentVisible: true,
    hasMarks: false,
    warnings: [],
    offsetX: 0,
    offsetY: 0,
    svg: '',
  };
  const sheet = {
    width: 1404,
    height: 1872,
    native,
    template: 'P Margin medium',
    patterns: stock,
    source: false,
    signal,
  };
  const art = await composeArtwork(sheet);
  assert.match(art.svg, /d="M 244 4643.3 L 244 4722"/);
  assert.deepEqual(art.warnings, []);
  assert.doesNotMatch((await composeArtwork({ ...sheet, source: true })).svg, /<path/);
  native.backgroundVisible = false;
  assert.doesNotMatch((await composeArtwork(sheet)).svg, /<path/);
});

test('calligraphy rules retain dashes and the small dots alias uses square dots', async () => {
  const guide = await stock.render('P Calligraphy large', 1404, 1872, signal);
  assert.match(
    guide,
    /d="M 5 65 L 1638 65"[^>]+stroke-width="0.5" stroke-linecap="square" stroke-linejoin="bevel" stroke-dasharray="6.5 8.5"/,
  );
  const dots = await stock.render('P Dots small', 1404, 1872, signal);
  assert.equal(dots, await stock.render('P Dots S', 1404, 1872, signal));
  assert.match(dots, /d="M 0 0 L 1 0 L 1 1 L 0 1 L 0 0 Z" stroke="#000000" fill="#000000"/);
});

test('custom templates resolve by stem and apply color, tiling, path and text rules', async () => {
  const custom = new DocumentTemplates(['book/templates/example.template'], async (path) => {
    assert.equal(path, 'book/templates/example.template');
    return {
      constants: [{ ink: '#10203080' }, { gap: '!0 && (17 % 10)' }, { pitch: 'gap === 7 ? 50 : 25' }],
      items: [
        {
          type: 'group',
          boundingBox: { x: 'pageLeft + 10', width: 'pitch', height: 20 },
          repeat: { columns: 'infinite' },
          children: [
            {
              type: 'path',
              strokeColor: 'ink',
              strokeWidth: 0,
              strokeDash: ['gap', 8],
              fillColor: '#abc',
              data: ['M', 0, 0, 'parentWidth', 0, 'C', 0, 0, 10, 2, 30, 'parentHeight', 'Z'],
            },
          ],
        },
        { type: 'text', fontSize: 12, bold: true, position: { x: 'parentWidth', y: 10 }, text: 'A < B & C' },
      ],
    };
  });
  for (const name of ['example:p', 'example:l']) {
    const svg = await custom.render(name, 150, 200, signal, 100);
    assert.equal(svg.match(/<path /g)?.length, 4);
    assert.match(svg, /d="M -40 0 L 10 0 C -40 0 -30 2 -10 20 Z"/);
    assert.match(svg, /d="M 110 0 L 160 0 C 110 0 120 2 140 20 Z"/);
    assert(svg.includes('stroke="#102030" stroke-opacity="' + 128 / 255 + '"'));
    assert.match(svg, /stroke-width="0.5"[^>]+stroke-dasharray="7 8"/);
    assert.match(svg, /<text x="125" y="10"[^>]+font-weight="700"[^>]*>A &lt; B &amp; C<\/text>/);
  }
});

test('ambiguous files, invalid paths, unbounded work and external paint values are rejected', async () => {
  const duplicate = new DocumentTemplates(['a/doc.template', 'b/doc.template'], async () => null);
  await assert.rejects(duplicate.render('doc:l', 1404, 1872, signal), /Multiple/);
  const path = { type: 'path', data: ['M', 0, 0, 'L', 100, 20] };
  for (const item of [
    { ...path, strokeDash: [0.01, 0.02] },
    { ...path, strokeDash: [-1, 2] },
    { ...path, data: ['M', 0, 0, 'L', 10000000, 0], strokeDash: [0.5] },
    { ...path, data: ['M', 1] },
    { ...path, strokeColor: 'url(https://example.invalid/pattern)' },
    { type: 'group', boundingBox: { height: 0.00001 }, repeat: { rows: 'down' }, children: [path] },
  ]) {
    const custom = new DocumentTemplates(['book/x.template'], async () => ({ items: [item] }));
    await assert.rejects(custom.render('x:p', 1404, 1872, signal), /unsupported or oversized/);
  }
});
