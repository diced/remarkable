import type { RmParagraph, RmText, RmTextSpan } from 'remarkable-rm';
import { escapeText } from './templates';
import sans from '@fontsource-variable/noto-sans/files/noto-sans-latin-wght-normal.woff2?inline';
import serif from '@fontsource-variable/eb-garamond/files/eb-garamond-latin-wght-normal.woff2?inline';
import ranges from '@fontsource-variable/noto-sans/unicode.json?raw';
// A relative path keeps Vite from treating the extensionless licenses as
// external JavaScript modules in the Node bundle.
import sansLicense from '../../node_modules/@fontsource-variable/noto-sans/LICENSE?raw';
import serifLicense from '../../node_modules/@fontsource-variable/eb-garamond/LICENSE?raw';

type Anchor = { x: number; y: number };
const families = { NotebookSans: sans, NotebookSerif: serif };
const subsets = {
  'latin-ext': () =>
    import('@fontsource-variable/noto-sans/files/noto-sans-latin-ext-wght-normal.woff2?inline'),
  greek: () => import('@fontsource-variable/noto-sans/files/noto-sans-greek-wght-normal.woff2?inline'),
  'greek-ext': () =>
    import('@fontsource-variable/noto-sans/files/noto-sans-greek-ext-wght-normal.woff2?inline'),
  cyrillic: () => import('@fontsource-variable/noto-sans/files/noto-sans-cyrillic-wght-normal.woff2?inline'),
  'cyrillic-ext': () =>
    import('@fontsource-variable/noto-sans/files/noto-sans-cyrillic-ext-wght-normal.woff2?inline'),
  devanagari: () =>
    import('@fontsource-variable/noto-sans/files/noto-sans-devanagari-wght-normal.woff2?inline'),
  vietnamese: () =>
    import('@fontsource-variable/noto-sans/files/noto-sans-vietnamese-wght-normal.woff2?inline'),
};
type Subset = keyof typeof subsets;
const coverage = new Map<string, Subset | 'latin'>();
const unicode = JSON.parse(ranges) as Record<Subset | 'latin', string>;
// Use the ranges shipped alongside the exact Fontsource font files. Prefer
// the base font for overlapping characters such as punctuation.
for (const name of [...(Object.keys(subsets) as Subset[]), 'latin' as const]) {
  for (const part of unicode[name].split(',')) {
    const [first, last = first] = part
      .slice(2)
      .split('-')
      .map((v) => parseInt(v, 16));
    for (let i = first; i <= last; i++) coverage.set(String.fromCodePoint(i), name);
  }
}
const fontCSS = (name: string, url: string) =>
  '@font-face{font-family:' + name + ";font-weight:100 900;src:url('" + url + "') format('woff2')}";
const css =
  '/*' +
  escapeText(sansLicense + '\n' + serifLicense) +
  '*/' +
  Object.entries(families)
    .map(([name, url]) => fontCSS(name, url))
    .join('');
const decoderSteps: Record<RmParagraph['style'], number> = {
  plain: 70,
  heading: 150,
  bold: 70,
  bullet: 35,
  bullet2: 35,
  checkbox: 35,
  'checkbox-checked': 35,
  numbered: 35,
};
const startID = '0:281474976710654',
  endID = '0:281474976710655';
// XML 1.0 forbids these control characters in text nodes.
// oxlint-disable-next-line no-control-regex
const xmlText = (s: string) => escapeText(s.replace(/[\x00-\x08\x0b\x0c\x0e-\x1f]/g, ''));

const loading = new Map<string, Promise<string>>();
function loadFont(name: string, source: () => Promise<string>) {
  const existing = loading.get(name);
  if (existing) return existing;
  const fontset = (self as unknown as { fonts: FontFaceSet }).fonts;
  const pending = source()
    .then(async (url) => {
      const face = await new FontFace(name, 'url(' + url + ')', { weight: '100 900' }).load();
      fontset.add(face);
      return url;
    })
    .catch((error) => {
      loading.delete(name);
      throw error;
    });
  loading.set(name, pending);
  return pending;
}

export async function notebookFonts() {
  await Promise.all(Object.entries(families).map(([name, url]) => loadFont(name, async () => url)));
}

async function pageFonts(text: RmText) {
  const used = new Set<Subset>();
  const warnings: string[] = [];
  let missing = false;
  let retryable = false;
  for (const p of text.paragraphs)
    for (const span of p.spans) {
      for (const char of span.text.normalize('NFC')) {
        const subset = coverage.get(char);
        if (subset && subset !== 'latin') used.add(subset);
        else if (!subset && !/\s/u.test(char)) missing = true;
      }
    }
  const faces = await Promise.all(
    [...used].map(async (subset) => {
      const name = 'Notebook-' + subset;
      try {
        const url = await loadFont(name, async () => (await subsets[subset]()).default);
        return fontCSS(name, url);
      } catch {
        used.delete(subset);
        retryable = true;
        return '';
      }
    }),
  );
  if (retryable) warnings.push('Some notebook fonts could not be loaded. Typed text may look different.');
  if (missing)
    warnings.push(
      'Some typed characters may appear as boxes because the offline fonts do not cover them.' +
        (import.meta.env.SSR ? ' Use read_pages with mode ocr for the original text.' : ''),
    );

  // Skia uses the first font in an SVG font-family list. Select each run
  // explicitly, keeping the original word and anchor positions intact.
  function runs(word: string) {
    if (!used.size) return xmlText(word);
    let result = '',
      current: Subset | undefined;
    for (const char of xmlText(word)) {
      const subset = coverage.get(char);
      const next = subset && subset !== 'latin' && used.has(subset) ? subset : undefined;
      if (current !== next) {
        if (current) result += '</tspan>';
        if (next) result += '<tspan font-family="Notebook-' + next + '">';
        current = next;
      }
      result += char;
    }
    return current ? result + '</tspan>' : result;
  }
  return {
    runs,
    warnings,
    retryable,
    css: css + faces.join(''),
    fallback: [...used].map((s) => ', Notebook-' + s).join(''),
  };
}

export async function layoutText(text: RmText, decoded: Map<string, number>, requested: Set<string>) {
  await notebookFonts();
  const fonts = await pageFonts(text);
  const ctx = new OffscreenCanvas(1, 1).getContext('2d')!;
  const anchors = new Map<string, Anchor>();
  // The decoder indexes live character IDs in reading order under each paragraph's original Y.
  const idsByRow = new Map<number, string[]>();
  for (const [id, y] of decoded) {
    if (id === startID || id === endID || id === '0:0') continue;
    const row = idsByRow.get(y);
    if (row) row.push(id);
    else idsByRow.set(y, [id]);
  }
  const out: string[] = ['<style>' + fonts.css + '</style>'];
  const left = text.position.x + 4,
    width = Math.max(32, text.width - 8);
  if (![left, width, text.position.y].every((v) => Number.isFinite(v) && Math.abs(v) < 131072))
    throw Error('Invalid text column.');
  let baseline = text.position.y,
    descent = 0,
    decoderY = text.position.y - 88,
    ordinal = 0;
  let first: Anchor | undefined, last: Anchor | undefined;
  for (const [index, para] of text.paragraphs.entries()) {
    const heading = para.style === 'heading',
      subheading = para.style === 'bold';
    const size = heading ? 64 : subheading ? 36 : 32,
      lineHeight = heading ? 76 : subheading ? 43 : 45.55;
    const ascent = 0.925 * size;
    baseline += index ? descent + 24 + (heading ? 64 : subheading ? 16 : 0) + ascent : 4 + ascent;
    descent = lineHeight - ascent;
    const family = heading ? 'NotebookSerif' : 'NotebookSans';
    const listed = ['bullet', 'bullet2', 'checkbox', 'checkbox-checked', 'numbered'].includes(para.style);
    const x = left + (listed ? (para.style === 'bullet2' ? 96 : 48) : 0);
    const column = width - (x - left);
    const rowIds = idsByRow.get(decoderY) ?? [];
    decoderY += decoderSteps[para.style];
    let columnX = 0,
      rowText = '',
      offset = 0,
      pendingBreak = false;
    // The newline's ID precedes the character IDs in every paragraph after the first.
    const skip = rowIds.length > para.spans.reduce((n, s) => n + s.text.length, 0) ? 1 : 0;
    if (skip && requested.has(rowIds[0])) anchors.set(rowIds[0], { x, y: baseline });
    first ??= { x, y: baseline };
    function line() {
      if (rowText)
        out.push(
          '<text xml:space="preserve" x="' +
            x +
            '" y="' +
            baseline +
            '" font-family="' +
            family +
            '" font-size="' +
            size +
            '">' +
            rowText +
            '</text>',
        );
      rowText = '';
      columnX = 0;
    }
    if (para.style === 'numbered') ordinal++;
    else ordinal = 0;
    if (para.style.startsWith('checkbox')) {
      const l = x - 36,
        t = baseline - 23;
      out.push(
        `<rect x="${l}" y="${t}" width="22" height="22" fill="none" stroke="#000000" stroke-width="2"/>`,
      );
      if (para.style === 'checkbox-checked')
        out.push(
          `<polyline points="${l + 4},${t + 11} ${l + 9},${t + 16} ${l + 18},${t + 5}" fill="none" stroke="#000000" stroke-width="3"/>`,
        );
    } else if (listed) {
      const mark = ordinal ? ordinal + '.' : '•';
      out.push(
        '<text x="' +
          (x - 12) +
          '" y="' +
          baseline +
          '" font-family="NotebookSans" text-anchor="end" font-size="' +
          size +
          '">' +
          mark +
          '</text>',
      );
    }
    function token(word: string, span: RmTextSpan) {
      if (pendingBreak) {
        baseline += lineHeight;
        pendingBreak = false;
      }
      if (word === '\u2028' || word === '\u2029' || word === '\n') {
        const id = rowIds[skip + offset++];
        if (requested.has(id)) anchors.set(id, { x: x + columnX, y: baseline });
        line();
        pendingBreak = true;
        return;
      }
      const weight = span.bold ? 700 : subheading ? 500 : 400;
      ctx.font = (span.italic ? 'italic ' : '') + weight + ' ' + size + 'px ' + family + fonts.fallback;
      // The original renderer calibrates the substitute fonts to the tablet's glyph widths.
      const stretch = heading
        ? span.bold
          ? 1.0966
          : span.italic
            ? 1.1177
            : 1.1425
        : span.italic
          ? 1.0364
          : subheading
            ? 0.9764
            : span.bold
              ? 0.9528
              : 0.9687;
      const display = word.normalize('NFC');
      const advance = ctx.measureText(display).width * stretch;
      if (advance > column && word.length > 1 && word.trim() && [...word].length > 1) {
        for (const char of word) token(char, span);
        return;
      }
      if (word.trim() && columnX && columnX + advance > column) {
        line();
        baseline += lineHeight;
      }
      for (let i = 0; i < word.length; i++) {
        const id = rowIds[skip + offset + i];
        if (requested.has(id))
          anchors.set(id, {
            x: x + columnX + ctx.measureText(word.slice(0, i)).width * stretch,
            y: baseline,
          });
      }
      offset += word.length;
      const attrs =
        ' font-weight="' +
        weight +
        '"' +
        (span.italic ? ' font-style="italic"' : '') +
        (span.strikethrough || para.style === 'checkbox-checked' ? ' text-decoration="line-through"' : '');
      rowText +=
        '<tspan x="' +
        (x + columnX) +
        '" textLength="' +
        advance +
        '" lengthAdjust="spacingAndGlyphs"' +
        attrs +
        '>' +
        fonts.runs(display) +
        '</tspan>';
      columnX += advance;
    }
    for (const span of para.spans)
      for (const word of span.text.match(/[\u2028\u2029\n]|[^\S\u2028\u2029\n]+|\S+/gu) ?? [])
        token(word, span);
    if (index === 0 || index < text.paragraphs.length - 1 || offset) last = { x: x + columnX, y: baseline };
    line();
  }
  if (first) {
    anchors.set(startID, first);
    anchors.set('0:0', first);
  }
  if (last) anchors.set(endID, last);
  return {
    drawing: out.join(''),
    anchors,
    bottom: baseline + descent + 24,
    warnings: fonts.warnings,
    retryable: fonts.retryable,
  };
}
