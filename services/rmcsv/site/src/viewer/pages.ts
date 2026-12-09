import { isRecord } from '../protocol/types';

// Page order and tombstones follow the tablet's .content format. Previews are
// identified by the page ID, never by a lexicographic sort of thumbnail names.
const limit = 20_000;
const pageID = /^[A-Za-z0-9_-]{1,120}$/;

export interface Page {
  id: string;
  thumbnail: string | null;
  scene: string | null;
  template: string;
  sourcePage: number | null;
  annotated: boolean;
}

function id(value: unknown): string {
  const s = typeof value === 'number' && Number.isSafeInteger(value) ? String(value) : value;
  if (typeof s !== 'string' || !pageID.test(s)) throw Error('Invalid native page identifier.');
  return s;
}

function field(value: unknown): unknown {
  return isRecord(value) && 'value' in value ? value.value : value;
}

function deleted(record: Record<string, unknown>): boolean {
  const marker = field(record.deleted);
  return marker && typeof marker === 'object' ? Object.keys(marker).length > 0 : Boolean(marker);
}

// The tablet assigns PDF backgrounds independently of sheet order. Negative
// redirects designate inserted notebook sheets; a missing modern redirect is blank.
export function documentPages(
  data: unknown,
  documentID: string,
  nativeFiles: readonly string[],
  pdfCount = 0,
  templates: readonly string[] = [],
): Page[] {
  const content = isRecord(data) ? data : {};
  const paths = new Set(nativeFiles);
  const scenes = new Map<string, string>();
  for (const file of paths) {
    if (!file.startsWith(documentID + '/') || !file.endsWith('.rm')) continue;
    const basename = file.split('/').at(-1)!.slice(0, -3);
    if (scenes.has(basename)) throw Error('More than one native scene has the same page identifier.');
    scenes.set(basename, file);
  }
  const hasPDF = paths.has(documentID + '.pdf');
  function sheet(page: string, source: unknown, template: unknown): Page {
    const thumb = documentID + '.thumbnails/' + page + '.png';
    // Preserve invalid redirects as unavailable backgrounds so they cannot silently point elsewhere.
    const background =
      source === undefined || source === null || source === -1
        ? null
        : typeof source === 'number' && Number.isSafeInteger(source) && source >= 0
          ? source
          : -2;
    const scene = scenes.get(page) ?? null;
    return {
      id: page,
      thumbnail: paths.has(thumb) ? thumb : null,
      scene,
      sourcePage: background,
      template: typeof template === 'string' ? template : '',
      annotated: scene !== null,
    };
  }
  const modern = isRecord(content.cPages) ? content.cPages.pages : undefined;
  if (modern != null && (!Array.isArray(modern) || modern.length > 100_000))
    throw Error('Invalid native page list.');
  if (Array.isArray(modern) && (modern.length || !hasPDF)) {
    const live = new Map<string, { page: Page; index: string; order: number }>();
    for (const [order, row] of modern.entries()) {
      if (!isRecord(row)) throw Error('Invalid native page record.');
      if (deleted(row)) continue;
      const page = id(row.id),
        index = field(row.idx) ?? '';
      if (typeof index !== 'string') throw Error('Invalid native page order.');
      const current = live.get(page);
      if (!current || index < current.index)
        live.set(page, { page: sheet(page, field(row.redir), field(row.template)), index, order });
      if (live.size > limit) throw Error('The native document has too many pages.');
    }
    return [...live.values()]
      .sort((a, b) => (a.index < b.index ? -1 : a.index > b.index ? 1 : a.order - b.order))
      .map((row) => row.page);
  }
  const listed = content.pages ?? [],
    redirects = content.redirectionPageMap ?? [];
  if (!Array.isArray(listed) || !Array.isArray(redirects)) throw Error('Invalid native page list.');
  const stated = Number(content.pageCount || 0);
  if (!Number.isSafeInteger(stated) || stated < 0) throw Error('Invalid native page count.');
  const count = Math.max(stated, listed.length, redirects.length) || (hasPDF ? pdfCount : scenes.size);
  if (count > limit) throw Error('The native document has too many pages.');
  const fallback = !listed.length && !stated && !redirects.length && !hasPDF ? [...scenes.keys()].sort() : [];
  return Array.from({ length: count }, (_, i) =>
    sheet(
      id(listed[i] ?? fallback[i] ?? i),
      i < redirects.length ? redirects[i] : hasPDF ? i : null,
      templates[i],
    ),
  );
}

export function thumbnailBlob(bytes: Uint8Array<ArrayBuffer>): Blob {
  const signature = [137, 80, 78, 71, 13, 10, 26, 10];
  if (!(bytes instanceof Uint8Array) || bytes.length < 33 || !signature.every((v, i) => bytes[i] === v)) {
    throw Error('Invalid tablet preview.');
  }
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
  const w = view.getUint32(16),
    h = view.getUint32(20);
  if (view.getUint32(8) !== 13 || view.getUint32(12) !== 0x49484452 || !w || !h || w * h > 16_000_000)
    throw Error('Invalid tablet preview dimensions.');
  return new Blob([bytes], { type: 'image/png' });
}
