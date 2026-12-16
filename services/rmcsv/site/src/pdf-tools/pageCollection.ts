import type { CollectionDocument } from './sources';

export interface CollectedPage {
  id: string;
  pageId: string;
  page: number;
}

export const collectionLimit = 20_000;

function parse(raw: string | null): CollectedPage[] {
  if (!raw) return [];
  try {
    const entries: unknown = JSON.parse(raw);
    if (!Array.isArray(entries)) return [];
    const pages: CollectedPage[] = [];
    for (const entry of entries) {
      if (pages.length === collectionLimit) break;
      if (!entry) continue;
      const { id, pageId, page } = entry;
      if (typeof id === 'string' && typeof pageId === 'string' && Number.isSafeInteger(page) && page > 0)
        pages.push({ id, pageId, page });
    }
    return pages;
  } catch {
    return [];
  }
}

// Shared by every revision in one sign-in. Only opaque IDs and page positions
// go to storage. Document names always come from the current library.
export function createPageCollection(vault: string) {
  const key = 'rmcsv/reader/collection/' + encodeURIComponent(vault);
  const listeners = new Set<() => void>();
  let raw: string | null | undefined;
  let pages: CollectedPage[] = [];
  let temporary = false;

  function read() {
    if (!temporary) {
      try {
        const current = localStorage.getItem(key);
        if (current !== raw) {
          raw = current;
          pages = parse(raw);
        }
      } catch {
        // Continue with this window's collection.
      }
    }
    return pages;
  }
  function publish() {
    for (const update of listeners) update();
  }
  function changed(event: StorageEvent) {
    if (event.key !== key && event.key !== null) return;
    const previous = pages;
    if (read() !== previous) publish();
  }
  function write(next: CollectedPage[]) {
    pages = next;
    raw = JSON.stringify(pages);
    try {
      localStorage.setItem(key, raw);
      temporary = false;
    } catch {
      temporary = true;
    }
    publish();
  }
  function remove(entry: CollectedPage) {
    write(read().filter((p) => p.id !== entry.id || p.pageId !== entry.pageId || p.page !== entry.page));
  }
  return {
    read,
    remove,
    snapshot: () => (listeners.size ? pages : read()),
    subscribe(update: () => void) {
      if (!listeners.size) window.addEventListener('storage', changed);
      listeners.add(update);
      read();
      return () => {
        listeners.delete(update);
        if (!listeners.size) window.removeEventListener('storage', changed);
      };
    },
    toggle(doc: CollectionDocument, page: number) {
      const pageId = doc.pages[page - 1]?.id;
      if (!pageId) return;
      const current = read();
      const entry = current.find((p) => resolveCollectedPage(p, doc) === page);
      if (entry) remove(entry);
      else if (current.length < collectionLimit) write([...current, { id: doc.id, page, pageId }]);
    },
  };
}

const indices = new WeakMap<CollectionDocument, Map<string, number>>();

export function resolveCollectedPage(entry: CollectedPage, doc: CollectionDocument): number | null {
  if (entry.id !== doc.id) return null;
  if (doc.pages[entry.page - 1]?.id === entry.pageId) return entry.page;
  let byId = indices.get(doc);
  if (!byId) {
    byId = new Map(doc.pages.map((p, i) => [p.id, i + 1]));
    indices.set(doc, byId);
  }
  return byId.get(entry.pageId) ?? null;
}
