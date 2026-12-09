import { isRecord } from '../protocol/types';

// Page order and tombstones follow the tablet's .content format. Previews are
// identified by the page ID, never by a lexicographic sort of thumbnail names.
const limit = 20_000;
const pageID = /^[A-Za-z0-9_-]{1,120}$/;

export interface Page {
  id: string;
  thumbnail: string | null;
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

export function documentPages(data: unknown, documentID: string, nativeFiles: readonly string[]): Page[] {
  const content = isRecord(data) ? data : {};
  const paths = new Set(nativeFiles);
  const pathFor = (page: string) => {
    const path = documentID + '.thumbnails/' + page + '.png';
    return paths.has(path) ? path : null;
  };
  const modern = isRecord(content.cPages) ? content.cPages.pages : undefined;
  let ordered: string[];
  if (modern !== undefined && modern !== null) {
    if (!Array.isArray(modern) || modern.length > 100_000) throw Error('Invalid native page list.');
    const live = new Map<string, { page: string; index: string; order: number }>();
    let order = 0;
    for (const row of modern) {
      if (!isRecord(row)) throw Error('Invalid native page record.');
      if (deleted(row)) continue;
      const page = id(row.id),
        index = field(row.idx) ?? '';
      if (typeof index !== 'string') throw Error('Invalid native page order.');
      const current = live.get(page);
      if (!current || index < current.index) live.set(page, { page, index, order });
      if (live.size > limit) throw Error('The native document has too many pages.');
      ++order;
    }
    ordered = [...live.values()]
      .sort((a, b) => (a.index < b.index ? -1 : a.index > b.index ? 1 : a.order - b.order))
      .map((row) => row.page);
  } else {
    const listed = content.pages ?? [],
      redirects = content.redirectionPageMap ?? [];
    if (!Array.isArray(listed) || !Array.isArray(redirects)) throw Error('Invalid native page list.');
    const stated = Number(content.pageCount || 0);
    if (!Number.isSafeInteger(stated) || stated < 0) throw Error('Invalid native page count.');
    const count = Math.max(stated, listed.length, redirects.length);
    if (count > limit) throw Error('The native document has too many pages.');
    ordered = Array.from({ length: count }, (_, i) => (i < listed.length ? id(listed[i]) : String(i)));
    if (!count) {
      // Older notebooks can omit their list. Use the same scene-file fallback
      // as the original reader. Orphan thumbnails are never promoted to pages.
      const prefix = documentID + '/';
      ordered = [...paths]
        .filter((p) => p.startsWith(prefix) && p.endsWith('.rm'))
        .map((p) => p.slice(prefix.length, -3))
        .filter((p) => pageID.test(p))
        .sort();
      if (ordered.length > limit) throw Error('The native document has too many pages.');
    }
  }
  return ordered.map((page) => ({ id: page, thumbnail: pathFor(page) }));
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
