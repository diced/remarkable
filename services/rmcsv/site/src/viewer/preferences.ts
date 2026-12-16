import type { ReadingAnchor } from './pageLayout';
import type { RenderedDocument } from '../render/pages';
import { isRecord } from '../protocol/types';
export function preference(key: string) {
  try {
    return window.localStorage.getItem('rmcsv/reader/' + key) ?? '';
  } catch {
    return '';
  }
}
export function save(key: string, value: string) {
  try {
    window.localStorage.setItem('rmcsv/reader/' + key, value);
  } catch {
    /* Storage may be disabled. */
  }
}
export function positionKey(vault: string, id: string) {
  return 'position/' + vault + '/' + id;
}

export function position(key: string, book: RenderedDocument): { page: number; anchor?: ReadingAnchor } {
  try {
    const data: unknown = JSON.parse(preference(key));
    if (
      isRecord(data) &&
      typeof data.page === 'number' &&
      Number.isSafeInteger(data.page) &&
      data.page >= 1
    ) {
      for (const id of [data.id, data.next, data.previous]) {
        if (typeof id !== 'string') continue;
        const i = book.pages.findIndex((p) => p.id === id);
        if (i < 0) continue;
        const page = i + 1;
        if (
          id === data.id &&
          typeof data.x === 'number' &&
          Number.isFinite(data.x) &&
          typeof data.y === 'number' &&
          Number.isFinite(data.y)
        ) {
          const gap = typeof data.gap === 'number' && Number.isFinite(data.gap) ? data.gap : undefined;
          return { page, anchor: { page, x: data.x, y: data.y, gap } };
        }
        return { page };
      }
      return { page: Math.max(1, Math.min(book.pages.length, data.page)) };
    }
  } catch {
    /* A new notebook has no reading position. */
  }
  return { page: book.initialPage + 1 };
}
