import type { PDFDocumentProxy, PDFPageProxy } from 'pdfjs-dist/legacy/build/pdf.mjs';
import type { TextItem } from 'pdfjs-dist/types/src/display/api';
import { parse } from 'remarkable-rm';
import { prepareNative } from '../src/render/nativeFormat';
import type { Book } from './pages';
import { pdfTextReader } from './optionalText';

function nativeText(bytes: Uint8Array, warnings: Set<string>) {
  if (bytes.byteLength > 8 << 20) throw Error();
  const scene = prepareNative(bytes, 'text');
  for (const warning of scene.warnings) warnings.add(warning);
  const root = scene.input.length ? parse(scene.input).pages[0].rootText : undefined;
  if (scene.input.length && !root) warnings.add('Some typed notebook text could not be decoded.');
  const text =
    root?.paragraphs
      .map((p) => {
        const prefix = p.style === 'checkbox' ? '☐ ' : p.style === 'checkbox-checked' ? '☑ ' : '';
        return prefix + p.spans.map((span) => span.text).join('');
      })
      .join('\n') ?? '';
  return { text, documentVisible: scene.documentVisible };
}

// PDF.js can omit hasEOL when moving between a page and an embedded Form.
// Measure perpendicular displacement from the baseline so rotated words stay
// joined. Allow small offsets for superscripts and rounding between glyphs.
function differentLine(a: TextItem, b: TextItem) {
  const left = a.transform,
    right = b.transform;
  const i = a.dir === 'ttb' ? 2 : 0,
    j = b.dir === 'ttb' ? 2 : 0;
  const x = left[i],
    y = left[i + 1],
    u = right[j],
    v = right[j + 1];
  const length = Math.hypot(x, y),
    next = Math.hypot(u, v);
  if (!length || !next) return false;
  if (x * u + y * v < 0.95 * length * next) return true;
  const distance = Math.abs(x * (right[5] - left[5]) - y * (right[4] - left[4])) / length;
  return distance > 0.7 * Math.max(i ? a.width : a.height, j ? b.width : b.height);
}

export async function textPages(book: Book, pdf?: PDFDocumentProxy) {
  const text: string[] = [];
  const warnings = new Set<string>();
  const readText = pdfTextReader(pdf, warnings);
  // Include JSON escaping and a slot for every requested page even when truncated.
  let remaining = (16 << 20) - 1024 - book.pages.length * 3;
  let truncated = false;
  let readable = false;
  const cached = new Map<number, string>();
  for (const number of book.pages) {
    if (truncated) {
      text.push('');
      continue;
    }
    const page = book.sheets[number - 1];
    let value = cached.get(number);
    if (value === undefined) {
      let annotation;
      try {
        annotation = page.scene ? nativeText(book.data.get(page.scene)!, warnings) : null;
      } catch {
        // The native visibility flag is unknown. Never expose a possibly
        // hidden source sheet, but continue searching the rest of the book.
        warnings.add('Text from unreadable notebook sheets was omitted. Try a smaller page range.');
        cached.set(number, '');
        text.push('');
        continue;
      }
      readable = true;
      let original = '';
      if (pdf && page.sourcePage !== null && annotation?.documentVisible !== false) {
        let source: PDFPageProxy | undefined;
        try {
          source = await pdf.getPage(page.sourcePage + 1);
          const content = await readText(source);
          const chunks: string[] = [];
          let previous: TextItem | undefined;
          for (const item of content.items) {
            if (!('str' in item)) continue;
            if (/\S/.test(item.str)) {
              if (previous && differentLine(previous, item)) chunks.push('\n');
              previous = item;
            }
            chunks.push(item.str);
            if (item.hasEOL) {
              chunks.push('\n');
              previous = undefined;
            }
          }
          original = chunks.join('').trim();
        } catch {
          warnings.add('Some original PDF text could not be read. Check those pages with an image preview.');
        } finally {
          source?.cleanup();
        }
      }
      // A phrase may wrap within a source, but must not join printed text
      // to an unrelated typed annotation on the same sheet.
      value = [original, annotation?.text].filter(Boolean).join('\n\n');
      cached.set(number, value);
    }
    const size = Buffer.byteLength(JSON.stringify(value)) - 2;
    if (size > remaining) {
      let low = 0,
        high = Math.min(value.length, remaining);
      while (low < high) {
        const mid = Math.ceil((low + high) / 2);
        if (Buffer.byteLength(JSON.stringify(value.slice(0, mid))) - 2 <= remaining) low = mid;
        else high = mid - 1;
      }
      // A UTF-16 boundary can bisect a non-BMP glyph.
      if (low > 0 && value.charCodeAt(low - 1) >= 0xd800 && value.charCodeAt(low - 1) <= 0xdbff) low--;
      value = value.slice(0, low);
      truncated = true;
      warnings.add('Text output was truncated. Request fewer pages.');
    }
    remaining -= size;
    text.push(value);
  }
  if (!readable) throw Error('No requested sheet could be decoded.');
  return { count: book.sheets.length, text, warnings: [...warnings], ...(truncated && { truncated: true }) };
}
