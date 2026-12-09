import type { Library } from '../library/types';
import type { CollectionDocument } from './sources';

export type CollectedPage = {
  id: string;
  version: string;
  page: number;
  pageId?: string;
  name: string;
};

function storageKey(session: Library) {
  return 'rmcsv/reader/collection/' + encodeURIComponent(session.head.vault);
}

const memory = new WeakMap<Library, { raw: string | null; pages: CollectedPage[]; temporary?: boolean }>();
const changeEvent = 'rmcsv-collection-change';

export function subscribeCollection(update: () => void) {
  window.addEventListener('storage', update);
  window.addEventListener(changeEvent, update);
  return () => {
    window.removeEventListener('storage', update);
    window.removeEventListener(changeEvent, update);
  };
}

export function readCollection(session: Library): CollectedPage[] {
  const prev = memory.get(session);
  let raw = prev?.raw ?? null;
  try {
    if (!prev?.temporary) raw = localStorage.getItem(storageKey(session));
  } catch {
    /* Keep this sign-in's collection when browser storage is disabled. */
  }
  if (prev && prev.raw === raw) return prev.pages;
  let pages: CollectedPage[] = [];
  try {
    const entries: unknown = JSON.parse(raw || '[]');
    if (Array.isArray(entries))
      pages = entries
        .filter(
          (e) =>
            e &&
            typeof e.id === 'string' &&
            typeof e.version === 'string' &&
            typeof e.pageId === 'string' &&
            Number.isInteger(e.page) &&
            e.page > 0,
        )
        .slice(0, 20000)
        .map((e) => ({ ...e, name: session.docs.get(e.id)?.title ?? 'Unavailable document' }));
  } catch {
    /* An invalid local list can be replaced by the next selection. */
  }
  memory.set(session, { raw, pages });
  return pages;
}

function write(session: Library, pages: CollectedPage[]) {
  const raw = JSON.stringify(pages.map(({ id, version, page, pageId }) => ({ id, version, page, pageId })));
  let temporary = false;
  try {
    localStorage.setItem(storageKey(session), raw);
  } catch {
    temporary = true;
  }
  memory.set(session, { raw, pages, temporary });
  window.dispatchEvent(new Event(changeEvent));
}

const indices = new WeakMap<CollectionDocument, Map<string, number>>();

export function resolveCollectedPage(entry: CollectedPage, doc: CollectionDocument): number | null {
  if (entry.id !== doc.id) return null;
  if (entry.version === doc.version)
    return entry.page >= 1 && entry.page <= doc.pages.length ? entry.page : null;
  if (!entry.pageId) return null;
  if (doc.pages[entry.page - 1]?.id === entry.pageId) return entry.page;
  let byId = indices.get(doc);
  if (!byId) {
    byId = new Map(doc.pages.map((p, i) => [p.id, i + 1]));
    indices.set(doc, byId);
  }
  return byId.get(entry.pageId) ?? null;
}

export function removeCollectedPage(session: Library, entry: CollectedPage) {
  write(
    session,
    readCollection(session).filter(
      (p) => p.id !== entry.id || p.version !== entry.version || p.page !== entry.page,
    ),
  );
}

export function toggleCollectedPage(session: Library, doc: CollectionDocument, page: number) {
  const pages = readCollection(session);
  const saved = pages.find((p) => resolveCollectedPage(p, doc) === page);
  if (saved) removeCollectedPage(session, saved);
  else if (pages.length < 20000)
    write(session, [
      ...pages,
      {
        id: doc.id,
        version: doc.version,
        name: doc.name,
        page,
        pageId: doc.pages[page - 1]?.id,
      },
    ]);
}
