import { arrange, fullCrop, type Crop, type Page, type Selection, type SourceGroup } from './editorModel';

export type PageCommand =
  | { type: 'keep' | 'remove' | 'split' }
  | { type: 'move'; index: number }
  | { type: 'crop'; crop: Crop }
  | { type: 'notes'; paper: 'lined' | 'blank' }
  | { type: 'interleave'; front: SourceGroup; back: SourceGroup; reverse: boolean };

export function applyPageCommand(
  pages: Page[],
  selection: Selection,
  command: PageCommand,
  allocateKey: () => number,
): { pages: Page[]; selection: Selection; reveal?: number } {
  const selected = (page: Page) => selection.keys.has(page.key);
  switch (command.type) {
    case 'keep':
      return { pages: pages.filter(selected), selection, reveal: selection.anchor };
    case 'remove': {
      const remaining = pages.filter((page) => !selected(page));
      const index = pages.findIndex((page) => page.key === selection.anchor);
      const anchor = remaining[Math.max(0, Math.min(remaining.length - 1, index))]?.key ?? 0;
      return { pages: remaining, selection: { keys: new Set(), anchor } };
    }
    case 'move':
      return {
        pages: arrange(pages, selection.keys, command.index),
        selection,
        reveal: pages.find(selected)?.key,
      };
    case 'crop':
      return {
        pages: pages.map((page) => (selected(page) ? { ...page, crop: { ...command.crop } } : page)),
        selection,
      };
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
      const sources = new Set([...front.keys, ...back.keys]);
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
