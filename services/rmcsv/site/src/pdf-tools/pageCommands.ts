import { annotatedSelection } from '../export/selection';
import {
  arrange,
  fullCrop,
  sides,
  type Crop,
  type Page,
  type Selection,
  type SourceGroup,
} from './editorModel';

export type PageCommand =
  | { type: 'keep' | 'remove' | 'split' }
  | { type: 'move'; index: number }
  | { type: 'crop'; crop: Crop }
  | { type: 'notes'; paper: 'lined' | 'blank' }
  | { type: 'interleave'; front: SourceGroup; back: SourceGroup; reverse: boolean };

export function cropPages(pages: Page[], selected: Set<number>, crop: Crop) {
  const changes = (page: Page) =>
    selected.has(page.key) && sides.some((side) => (page.crop?.[side] ?? 0) !== crop[side]);
  if (!pages.some(changes)) return pages;
  return pages.map((page) => (changes(page) ? { ...page, crop } : page));
}

export async function annotatedDraft(
  pages: Page[],
  groups: SourceGroup[],
  before: boolean,
  after: boolean,
  signal: AbortSignal,
  status: (text: string) => void,
): Promise<Selection> {
  const marked = new Map<string, Set<number>>();
  for (const group of groups) {
    if (!('doc' in group.source)) continue;
    const { book, name } = group.source.doc;
    const within = new Set<number>();
    for (const page of group.pages) if (!page.note) within.add(page.page);
    status('Finding annotations in ' + name);
    const hits = await book.annotatedPages(signal, { within });
    signal.throwIfAborted();
    marked.set(group.id, new Set(hits));
  }

  // Neighbors are adjacent in the edited PDF, even after inserting notes or interleaving scans.
  const numbers: number[] = [];
  pages.forEach((page, index) => {
    if (!page.note && marked.get(page.source)?.has(page.page)) numbers.push(index + 1);
  });
  const range = annotatedSelection(numbers, pages.length, before, after);
  const keys = new Set(Array.from(range, (n) => pages[n - 1].key));
  return { keys, anchor: keys.values().next().value ?? 0 };
}

export function applyPageCommand(
  pages: Page[],
  selection: Selection,
  command: PageCommand,
  allocateKey: () => number,
): { pages: Page[]; selection: Selection; reveal?: number } {
  const selected = (page: Page) => selection.keys.has(page.key);
  switch (command.type) {
    case 'keep': {
      const kept = pages.filter(selected);
      const anchor = selection.keys.has(selection.anchor) ? selection.anchor : (kept[0]?.key ?? 0);
      return { pages: kept, selection: { keys: selection.keys, anchor }, reveal: anchor };
    }
    case 'remove': {
      const remaining = pages.filter((page) => !selected(page));
      // Keep the insertion point on the next surviving page, even for a disjoint selection.
      const index = pages.findIndex((page) => page.key === selection.anchor);
      const next = pages.find((page, i) => i >= index && !selected(page));
      const anchor = next?.key ?? remaining.at(-1)?.key ?? 0;
      return { pages: remaining, selection: { keys: new Set(), anchor }, reveal: anchor };
    }
    case 'move':
      return {
        pages: arrange(pages, selection.keys, command.index),
        selection,
        reveal: pages.find(selected)?.key,
      };
    case 'crop':
      return { pages: cropPages(pages, selection.keys, command.crop), selection };
    case 'notes':
      return {
        pages: pages.flatMap((page) =>
          selected(page) ? [page, { ...page, key: allocateKey(), note: command.paper }] : [page],
        ),
        selection,
      };
    case 'split': {
      let changed = false;
      const halves = pages.flatMap((page): Page[] => {
        if (!selected(page) || page.note || page.split) return [page];
        changed = true;
        const bounds = fullCrop(page, page.crop);
        const midpoint = (100 + bounds.left - bounds.right) / 2;
        return [
          { ...page, split: 'left', crop: undefined, bounds: { ...bounds, right: 100 - midpoint } },
          {
            ...page,
            key: allocateKey(),
            split: 'right',
            crop: undefined,
            bounds: { ...bounds, left: midpoint },
          },
        ];
      });
      if (!changed) throw new Error('Select a full page to split.');
      return { pages: halves, selection };
    }
    case 'interleave': {
      const { front, back, reverse } = command;
      const backs = reverse ? [...back.pages].reverse() : back.pages;
      const mixed: Page[] = [];
      for (let i = 0; i < Math.max(front.pages.length, backs.length); i++) {
        if (front.pages[i]) mixed.push(front.pages[i]);
        if (backs[i]) mixed.push(backs[i]);
      }
      const sources = new Set([front.id, back.id]);
      const at = pages.findIndex((page) => sources.has(page.source));
      return {
        pages: [
          ...pages.slice(0, at),
          ...mixed,
          ...pages.slice(at).filter((page) => !sources.has(page.source)),
        ],
        selection: { keys: new Set(mixed.map((p) => p.key)), anchor: mixed[mixed.length - 1].key },
        reveal: mixed[0].key,
      };
    }
  }
}
