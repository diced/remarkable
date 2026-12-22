import type { PDFDocumentProxy } from 'pdfjs-dist/legacy/build/pdf.mjs';
import { parse } from 'remarkable-rm';
import { prepareNative } from '../src/render/nativeFormat';
import type { Book } from './pages';

function nativeText(bytes: Uint8Array) {
  if (bytes.byteLength > 8 << 20) throw Error();
  const scene = prepareNative(bytes);
  const page = parse(scene.input).pages[0];
  const text =
    page.rootText?.paragraphs.map((p) => p.spans.map((span) => span.text).join('')).join('\n') ?? '';
  return { text, documentVisible: scene.documentVisible };
}

export async function textPages(book: Book, pdf?: PDFDocumentProxy) {
  const text: string[] = [];
  const warnings = new Set<string>();
  // Include JSON escaping and a slot for every requested page even when truncated.
  let remaining = (16 << 20) - 1024 - book.pages.length * 3;
  const cached = new Map<number, string>();
  for (const number of book.pages) {
    if (remaining <= 0) {
      warnings.add('Text output was truncated. Request fewer pages.');
      text.push('');
      continue;
    }
    const page = book.sheets[number - 1];
    let value = cached.get(number);
    if (value === undefined) {
      const annotation = page.scene ? nativeText(book.data.get(page.scene)!) : null;
      let original = '';
      if (pdf && page.sourcePage !== null && annotation?.documentVisible !== false) {
        const source = await pdf.getPage(page.sourcePage + 1);
        try {
          const content = await source.getTextContent();
          const chunks: string[] = [];
          for (const item of content.items) {
            if (!('str' in item)) continue;
            chunks.push(item.str);
            if (item.hasEOL) chunks.push('\n');
          }
          original = chunks.join('').trim();
        } finally {
          source.cleanup();
        }
      }
      value = [original, annotation?.text].filter(Boolean).join('\n');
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
      value = value.slice(0, low);
      warnings.add('Text output was truncated. Request fewer pages.');
    }
    remaining -= size;
    text.push(value);
  }
  return { count: book.sheets.length, text, warnings: [...warnings] };
}
