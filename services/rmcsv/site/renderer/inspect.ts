import type { PDFDocumentProxy, PDFPageProxy } from 'pdfjs-dist/legacy/build/pdf.mjs';
import type { OptionalContentConfig } from 'pdfjs-dist/types/src/display/optional_content_config';
import { parse, type RmItem } from 'remarkable-rm';
import { isRecord } from '../src/protocol/types';
import { imageMarker, prepareNative } from '../src/render/nativeFormat';
import type { Book } from './pages';

interface Detail {
  page: number;
  ink?: true;
  markup?: true;
  typed?: true;
  hidden?: true;
  unknown?: true;
  tasks?: number;
  done?: number;
  heading?: string;
  label?: string;
}
type Bookmark = { page: number; title: string; depth: number };

// Limit both input work and encoded JSON bytes. With 20,000 sheets the
// headings and labels together stay below 4 MiB even for non-ASCII text.
function compact(value: unknown, limit: number) {
  if (typeof value !== 'string') return;
  const head = value.slice(0, 2 * limit);
  let text = '',
    remaining = limit;
  for (const char of head.replace(/[\p{Cc}\p{Cf}\p{Cs}\s]+/gu, ' ').trim()) {
    remaining -= char === '"' || char === '\\' ? 2 : Buffer.byteLength(char);
    if (remaining < 0) return text.trimEnd() + '…';
    text += char;
  }
  if (text) return head.length === value.length ? text : text + '…';
}

function resumePage({ content, sheets }: Book) {
  const field = (v: unknown) => (isRecord(v) && 'value' in v ? v.value : v);
  const id = isRecord(content.cPages) ? field(content.cPages.lastOpened) : undefined;
  if (typeof id === 'string' || typeof id === 'number') {
    const index = sheets.findIndex((sheet) => sheet.id === String(id));
    if (index >= 0) return index + 1;
  }
  const last = field(content.lastOpenedPage);
  if (typeof last !== 'number' && !(typeof last === 'string' && /^\d+$/.test(last))) return;
  const n = Number(last);
  if (Number.isSafeInteger(n) && n >= 0 && n < sheets.length) return n + 1;
}

// Let the scene decoder resolve tombstones and invisible groups. No SVG,
// font layout, texture masks or capture image bytes are needed for inspection.
function inspectScene(bytes: Uint8Array, detail: Detail, source: boolean) {
  if (bytes.length > 8 << 20) throw Error();
  const scene = prepareNative(bytes);
  if (source && !scene.documentVisible) detail.hidden = true;
  if (scene.warnings.size) detail.unknown = true;
  const page = parse(scene.input).pages[0];
  let count = 0,
    points = 0;
  function visit(items: RmItem[], depth: number) {
    if (depth > 64) throw Error();
    for (const item of items) {
      if (++count > 32_000) throw Error();
      if (item.type === 'group') visit(item.items, depth + 1);
      if (item.type === 'stroke') {
        points += item.points.length;
        if (points > 240_000) throw Error();
        if (item.points.length && item.pen !== 'eraser' && item.pen !== 'eraser-area') detail.ink = true;
      }
      if (item.type === 'highlight') {
        if (item.rectangles.some((r) => r.width > 0 && r.height > 0)) detail.ink = true;
        if (!item.rectangles.length && item.text.startsWith(imageMarker)) {
          const capture = scene.captures[Number(item.text.slice(imageMarker.length))];
          if (capture && scene.names.has(capture.key)) detail.ink = true;
          else detail.unknown = true;
        }
      }
    }
  }
  for (const layer of page.layers) if (layer.visible) visit(layer.items, 0);
  // The decoder recovers from invalid root text by leaving it out.
  if (!page.rootText && prepareNative(bytes, 'text').input.length) detail.unknown = true;
  for (const p of page.rootText?.paragraphs ?? []) {
    if (p.style === 'checkbox') detail.tasks = (detail.tasks ?? 0) + 1;
    if (p.style === 'checkbox-checked') detail.done = (detail.done ?? 0) + 1;
    if (detail.tasks || detail.done || p.spans.some((s) => s.text.trim())) detail.typed = true;
    if (!detail.heading && p.style === 'heading')
      detail.heading = compact(p.spans.map((s) => s.text).join(''), 128);
  }
}

function visibleMarkup(annotation: unknown, view: number[]) {
  // PDF.js display intent can still include hidden annotation dictionaries.
  if (!isRecord(annotation) || annotation.hidden) return false;
  if ((Number(annotation.annotationFlags) & (1 | 2 | 32)) !== 0) return false;
  if (typeof annotation.opacity === 'number' && !(annotation.opacity > 0)) return false;
  const type = annotation.subtype;
  if (typeof type !== 'string' || ['Link', 'Popup', 'Widget', 'Screen'].includes(type)) return false;
  // The annotation rect and effective crop use unrotated PDF coordinates.
  const r = annotation.rect;
  if (!Array.isArray(r) || r.length !== 4 || !r.every(Number.isFinite)) throw Error();
  return (
    Math.max(view[0], r[0]) < Math.min(view[2], r[2]) && Math.max(view[1], r[1]) < Math.min(view[3], r[3])
  );
}

// getAnnotations omits /OC. PDF.js wraps the annotation itself in an OC
// operator pair immediately around beginAnnotation(id) and endAnnotation.
async function visibleInLayers(page: PDFPageProxy, ids: Set<string>, layers: OptionalContentConfig) {
  const { OPS } = await import('pdfjs-dist/legacy/build/pdf.mjs');
  const { fnArray, argsArray } = await page.getOperatorList();
  if (fnArray.length > 250_000) throw Error();
  // PDF.js defaults to visible for unknown group references, including
  // inside a membership dictionary. Validate references before evaluating.
  let remaining = 4096;
  function check(ref: unknown, depth = 0) {
    if (--remaining < 0 || depth > 16) throw Error();
    if (!Array.isArray(ref)) {
      if (!layers.getGroup(ref)) throw Error();
      return;
    }
    if (ref.length < 2 || !['And', 'Or', 'Not'].includes(ref[0])) throw Error();
    for (let i = 1; i < ref.length; i++) check(ref[i], depth + 1);
  }
  for (let i = 0; i < fnArray.length && ids.size; i++) {
    if (fnArray[i] !== OPS.beginAnnotation || !ids.delete(argsArray[i][0])) continue;
    if (fnArray[i - 1] !== OPS.beginMarkedContentProps || argsArray[i - 1][0] !== 'OC') return true;
    const group = argsArray[i - 1][1];
    if (group?.type === 'OCG') check(group.id);
    else if (group?.type === 'OCMD' && group.expression) check(group.expression);
    else if (group?.type === 'OCMD' && group.ids?.length) {
      if (group.policy && !['AnyOn', 'AllOn', 'AnyOff', 'AllOff'].includes(group.policy)) throw Error();
      for (const id of group.ids) check(id);
    } else throw Error();
    if (layers.isVisible(group)) return true;
  }
  // Some annotations have no display operators to establish visibility.
  if (ids.size) throw Error();
  return false;
}

type Outline = Awaited<ReturnType<PDFDocumentProxy['getOutline']>>;

async function inspectPDF(pdf: PDFDocumentProxy, visible: Map<number, Detail[]>, warnings: Set<string>) {
  // Group duplicate redirections once, after filtering hidden and unrequested
  // sheets. A bookmark or label must only refer to these live copies.
  const refs = new Map<string, number>();
  let layers: Promise<OptionalContentConfig | null> | undefined;
  let labels: string[] | null = null;
  try {
    labels = await pdf.getPageLabels();
  } catch {
    warnings.add('PDF page labels could not be read.');
  }
  for (const [index, rows] of visible) {
    const label = compact(labels?.[index], 48);
    if (label) for (const row of rows) row.label = label;
    try {
      const page = await pdf.getPage(index + 1);
      try {
        if (page.ref) refs.set(page.ref.num + ':' + page.ref.gen, index);
        const annotations = await page.getAnnotations({ intent: 'display' });
        const candidates = new Set<string>();
        for (const a of annotations.slice(0, 4096)) {
          if (visibleMarkup(a, page.view)) candidates.add(a.id);
        }
        if (candidates.size) {
          layers ??= pdf.getOptionalContentConfig().then((config) => (config.getOrder() ? config : null));
          const config = await layers;
          if (!config || (await visibleInLayers(page, candidates, config))) {
            for (const row of rows) row.markup = true;
          }
        }
        if (annotations.length > 4096) throw Error();
      } finally {
        page.cleanup();
      }
    } catch {
      for (const row of rows) row.unknown = true;
      warnings.add('Some PDF annotations could not be checked.');
    }
  }

  const outline: Bookmark[] = [];
  const bookmarkWarning = 'Some PDF bookmarks could not be included.';
  let visited = 0;
  async function destination(node: Outline[number]) {
    if (node.url || node.unsafeUrl || node.dest == null) return;
    let dest = node.dest;
    if (typeof dest === 'string') {
      try {
        dest = (await pdf.getDestination(dest)) ?? [];
      } catch {
        warnings.add(bookmarkWarning);
        return;
      }
    }
    const page = dest[0];
    if (typeof page === 'number') return page;
    if (page) return refs.get(page.num + ':' + page.gen);
  }
  async function walk(nodes: Outline, depth: number) {
    for (const node of nodes) {
      if (++visited > 2048 || depth > 32) throw Error();
      const source = await destination(node);
      const rows = source === undefined ? undefined : visible.get(source);
      const title = rows && compact(node.title, 160);
      if (title && rows) {
        for (const row of rows) {
          if (outline.length >= 256) throw Error();
          outline.push({ page: row.page, title, depth });
        }
      }
      if (node.items?.length) await walk(node.items, depth + 1);
    }
  }
  try {
    await walk((await pdf.getOutline()) ?? [], 0);
  } catch {
    warnings.add(bookmarkWarning);
  }
  return outline.length ? outline : undefined;
}

export async function inspectPages(book: Book, pdf?: PDFDocumentProxy) {
  const warnings = new Set<string>();
  const selected = new Map<number, Detail>();
  const visible = new Map<number, Detail[]>();
  for (const page of new Set(book.pages)) {
    const detail: Detail = { page };
    selected.set(page, detail);
    const { scene, sourcePage } = book.sheets[page - 1];
    if (scene) {
      try {
        inspectScene(book.data.get(scene)!, detail, sourcePage !== null);
      } catch {
        detail.unknown = true;
        continue; // Never assume an unreadable sheet has a visible PDF.
      } finally {
        if (detail.unknown) warnings.add('Some native annotations could not be checked.');
      }
    }
    if (sourcePage === null || detail.hidden) continue;
    const rows = visible.get(sourcePage) ?? [];
    rows.push(detail);
    visible.set(sourcePage, rows);
  }
  const outline = pdf && visible.size ? await inspectPDF(pdf, visible, warnings) : undefined;
  return {
    count: book.sheets.length,
    warnings: [...warnings],
    resume: resumePage(book),
    details: book.pages.map((number) => selected.get(number)!),
    outline,
  };
}
