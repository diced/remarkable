import type { Notebook } from './sources';
import type { LocalPDF, OutputPage } from './pdfToolsEngine';

export type Source = { name: string } & ({ doc: Notebook } | { file: File; pdf: LocalPDF });
export type Page = OutputPage & { key: number; split?: 'left' | 'right'; bounds?: Crop };
export type SourceGroup = { id: string; source: Source; pages: Page[] };
export type Crop = NonNullable<OutputPage['crop']>;
export type Tool = 'arrange' | 'crop' | 'notes' | 'split' | 'interleave' | 'annotated';
export type Selection = { keys: Set<number>; anchor: number };
export const maxPages = 20_000;
const cleanCrop: Crop = { top: 0, right: 0, bottom: 0, left: 0 };
export const defaultCrop: Crop = { top: 5, right: 5, bottom: 5, left: 5 };
export const sides = ['top', 'right', 'bottom', 'left'] as const;
const nothingSelected: Selection = { keys: new Set(), anchor: 0 };
// All sources in a draft belong to one pinned library revision.
export const remoteKey = (id: string) => 'document/' + id;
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

type RangeGesture = { pages: Page[]; base: Set<number>; start: number; add: boolean; result: Set<number> };

// A Shift range can shrink or change direction. Its starting index and original
// picks belong to one page order, even when an edit preserves the selected keys.
export function pickRange(
  pages: Page[],
  picked: Set<number>,
  index: number,
  from: number,
  previous: RangeGesture | null,
): RangeGesture {
  const { start, base, add } =
    previous?.pages === pages && previous.result === picked
      ? previous
      : { start: from >= 0 ? from : index, base: picked, add: !picked.has(pages[index].key) };
  const result = new Set(base);
  for (let i = Math.min(start, index); i <= Math.max(start, index); i++) {
    if (add) result.add(pages[i].key);
    else result.delete(pages[i].key);
  }
  return { pages, start, base, add, result };
}

type Snapshot = { pages: Page[]; selection: Selection };
type Draft = Snapshot & { undo: Snapshot[]; redo: Snapshot[] };
type Edit =
  | { type: 'replace'; pages: Page[]; selection: Selection; retained?: ReadonlySet<string> }
  | { type: 'select'; selection: Selection }
  | { type: 'undo' | 'redo' };

export function initialDraft({
  doc,
  current,
  empty,
}: {
  doc: Notebook;
  current: number;
  empty: boolean;
}): Draft {
  const source = remoteKey(doc.id);
  const pages = empty
    ? []
    : Array.from({ length: doc.pageCount }, (_, i) => ({ source, page: i + 1, key: i + 1 }));
  const page = pages[Math.max(0, Math.min(current - 1, pages.length - 1))];
  return {
    pages,
    selection: page ? { keys: new Set([page.key]), anchor: page.key } : nothingSelected,
    undo: [],
    redo: [],
  };
}

export function editDraft(state: Draft, action: Edit): Draft {
  if (action.type === 'select') return { ...state, selection: action.selection };
  const current = { pages: state.pages, selection: state.selection };
  if (action.type === 'replace') {
    // Page objects are immutable. Bound history by both edits and page references.
    // Never keep an extra PDF worker alive just for older undo steps.
    const { retained } = action;
    const undo = [current];
    let count = current.pages.length;
    for (const step of state.undo) {
      count += step.pages.length;
      if (undo.length >= 24 || count > 80_000) break;
      if (retained && step.pages.some((p) => !retained.has(p.source))) break;
      undo.push(step);
    }
    return { pages: action.pages, selection: action.selection, undo, redo: [] };
  }
  const [next, ...remaining] = state[action.type];
  if (!next) return state;
  return action.type === 'undo'
    ? { ...next, undo: remaining, redo: [current, ...state.redo] }
    : { ...next, redo: remaining, undo: [current, ...state.undo] };
}

export function groupSources(pages: Page[], sources: Map<string, Source>) {
  const groups = new Map<string, SourceGroup>();
  for (const page of pages) {
    let group = groups.get(page.source);
    if (!group) {
      group = { id: page.source, source: sources.get(page.source)!, pages: [] };
      groups.set(page.source, group);
    }
    group.pages.push(page);
  }
  return [...groups.values()];
}
