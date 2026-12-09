import type { RmParagraph, RmText, RmTextSpan } from 'remarkable-rm';
import { escapeText } from './templates';
import sans from '@fontsource-variable/noto-sans/files/noto-sans-latin-wght-normal.woff2?inline';
import serif from '@fontsource-variable/eb-garamond/files/eb-garamond-latin-wght-normal.woff2?inline';

type Anchor = { x: number; y: number };
const families = { NotebookSans: sans, NotebookSerif: serif };
const css = Object.entries(families)
  .map(
    ([name, url]) =>
      '@font-face{font-family:' + name + ";font-weight:100 900;src:url('" + url + "') format('woff2')}",
  )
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

export async function layoutText(text: RmText, decoded: Map<string, number>, requested: Set<string>) {
  const fontset = (self as unknown as { fonts: FontFaceSet }).fonts;
  await Promise.all(
    Object.entries(families).map(async ([name, url]) => {
      const face = await new FontFace(name, 'url(' + url + ')', { weight: '100 900' }).load();
      fontset.add(face);
    }),
  );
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
  const out: string[] = ['<style>' + css + '</style>'];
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
    if (listed) {
      const mark = ordinal
        ? ordinal + '.'
        : para.style.startsWith('checkbox')
          ? para.style === 'checkbox'
            ? '☐'
            : '☑'
          : '•';
      out.push(
        '<text x="' +
          (x - 12) +
          '" y="' +
          baseline +
          '" text-anchor="end" font-size="' +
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
      ctx.font = (span.italic ? 'italic ' : '') + weight + ' ' + size + 'px ' + family;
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
      const advance = ctx.measureText(word).width * stretch;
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
        xmlText(word) +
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
  return { drawing: out.join(''), anchors, bottom: baseline + descent + 24 };
}
