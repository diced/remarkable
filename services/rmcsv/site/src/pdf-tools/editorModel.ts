import type { Notebook } from './sources';
import type { LocalPDF, OutputPage } from './pdfToolsEngine';

export type Source = { name: string } & ({ doc: Notebook } | { file: File; pdf: LocalPDF });
export type Page = OutputPage & { key: number; split?: 'left' | 'right'; bounds?: Crop };
export type SourceGroup = { id: string; source: Source; keys: string[]; pages: Page[] };
export type Crop = NonNullable<OutputPage['crop']>;
export type Tool = 'arrange' | 'crop' | 'notes' | 'split' | 'interleave' | 'annotated';
export type Selection = { keys: Set<number>; anchor: number };
export const maxPages = 20_000;
const cleanCrop: Crop = { top: 0, right: 0, bottom: 0, left: 0 };
export const defaultCrop: Crop = { top: 5, right: 5, bottom: 5, left: 5 };
export const sides = ['top', 'right', 'bottom', 'left'] as const;
const nothingSelected: Selection = { keys: new Set(), anchor: 0 };
export const remoteKey = (doc: Notebook) => 'document/' + doc.id + '/' + doc.version;
// Keep the bounds of a split separate so later margin edits stay inside that half.
export function fullCrop(page: Page, crop = cleanCrop): Crop {
  const bounds = page.bounds ?? cleanCrop;
  const width = 1 - (bounds.left + bounds.right) / 100;
  const height = 1 - (bounds.top + bounds.bottom) / 100;
  return {
    top: bounds.top + height * crop.top,
    bottom: bounds.bottom + height * crop.bottom,
    left: bounds.left + width * crop.left,
    right: bounds.right + width * crop.right,
  };
}

export function pageLabel(page: Page, source: Source) {
  if (page.note) return page.note === 'lined' ? 'Lined note' : 'Blank note';
  const half = page.split ? ' (' + page.split + ')' : '';
  return source.name + ', page ' + page.page + half;
}

export function arrange(pages: Page[], keys: Set<number>, start: number) {
  const moved = pages.filter((p) => keys.has(p.key));
  const rest = pages.filter((p) => !keys.has(p.key));
  const at = Math.max(0, Math.min(start, rest.length));
  return [...rest.slice(0, at), ...moved, ...rest.slice(at)];
}

type Snapshot = { pages: Page[]; selection: Selection };
type Draft = Snapshot & { undo: Snapshot | null };
type Edit =
  | { type: 'replace'; pages: Page[]; selection: Selection }
  | { type: 'select'; selection: Selection }
  | { type: 'undo' };

export function initialDraft({
  doc,
  current,
  empty,
}: {
  doc: Notebook;
  current: number;
  empty: boolean;
}): Draft {
  const source = remoteKey(doc);
  const pages = empty
    ? []
    : Array.from({ length: doc.pageCount }, (_, i) => ({ source, page: i + 1, key: i + 1 }));
  const page = pages[Math.max(0, Math.min(current - 1, pages.length - 1))];
  return {
    pages,
    selection: page ? { keys: new Set([page.key]), anchor: page.key } : nothingSelected,
    undo: null,
  };
}

export function editDraft(state: Draft, action: Edit): Draft {
  switch (action.type) {
    case 'select':
      return { ...state, selection: action.selection };
    case 'replace':
      return {
        pages: action.pages,
        selection: action.selection,
        undo: { pages: state.pages, selection: state.selection },
      };
    case 'undo':
      return state.undo ? { ...state.undo, undo: null } : state;
  }
}

export function groupSources(pages: Page[], sources: Map<string, Source>) {
  const groups = new Map<string, SourceGroup>(),
    byVersion = new Map<string, SourceGroup>();
  for (const page of pages) {
    let group = byVersion.get(page.source);
    if (!group) {
      const source = sources.get(page.source)!;
      const id = 'doc' in source ? 'document/' + source.doc.id : page.source;
      group = groups.get(id) ?? { id, source, keys: [], pages: [] };
      groups.set(id, group);
      byVersion.set(page.source, group);
      group.keys.push(page.source);
    }
    group.pages.push(page);
  }
  return [...groups.values()];
}
