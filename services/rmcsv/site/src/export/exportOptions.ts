import type { ExportFormat } from './documentExport';
import { parsePages } from './selection';

export type Mode = 'current' | 'all' | 'range' | 'annotated';
export type Options = {
  format: ExportFormat;
  mode: Mode;
  text?: string;
  before: boolean;
  after: boolean;
  review: boolean;
};
export type Revision = {
  order: string;
  ids: string[];
  draft?: { hash: string; options: Options; current: number };
};
export const initial: Options = {
  format: 'pdf',
  mode: 'current',
  before: false,
  after: false,
  review: false,
};
export const formats: Record<ExportFormat, string> = {
  pdf: 'Combined PDF',
  zip: 'Individual PDFs in a ZIP',
  png: 'PNG images',
  svg: 'SVG images',
  rmdoc: 'Original .rmdoc',
  'original-pdf': 'Original PDF',
  epub: 'Original EPUB',
};
export const errorText = (err: unknown) =>
  err instanceof Error ? err.message : 'The document could not be opened.';
export const displayPage = (value: number, count: number) => Math.max(1, Math.min(value, count || 1));

export function fromURL(next: Revision, previous?: Revision, stable = true) {
  const search = new URLSearchParams(location.hash.split('?')[1]);
  // A signed refresh can remount the picker before its history write. Only
  // use the in-memory picks if the user hasn't navigated to a different URL.
  if (previous?.draft?.hash === location.hash)
    setParams(search, previous.draft.options, previous, previous.draft.current);
  const format = search.get('format') ?? '';
  const selection = search.get('pages') ?? '';
  const saved = search.get('mode');
  let mode: Mode = 'current';
  // Thumbnail picks and typed ranges now share the same editable field.
  if (saved === 'range' || saved === 'picked') mode = 'range';
  else if (selection === 'all' || selection === 'annotated') mode = selection;
  else if (saved !== 'current' && selection) mode = 'range';
  const options: Options = {
    ...initial,
    format: Object.hasOwn(formats, format) ? (format as ExportFormat) : 'pdf',
    mode,
    text: mode === 'range' && selection.length <= 120_000 ? selection : undefined,
    before: search.get('before') === '1',
    after: search.get('after') === '1',
    review: search.get('review') === '1',
  };
  const oldOrder = search.get('order');
  if (oldOrder && oldOrder !== next.order && !['all', 'annotated'].includes(mode)) {
    const old = stable && previous?.order === oldOrder ? parsePages(selection, previous.ids.length) : null;
    options.mode = 'range';
    if (previous && old && typeof old !== 'string') {
      const remapped = old.remap(previous.ids, next.ids);
      options.text = remapped.toText();
      options.review ||= remapped.size !== old.size;
    } else {
      options.text = '';
      options.review = true;
    }
  }
  return options;
}

function setParams(params: URLSearchParams, options: Options, revision: Revision, current: number) {
  params.set('page', String(current));
  params.set('format', options.format);
  params.set('mode', options.mode);
  params.set(
    'pages',
    options.mode === 'range'
      ? (options.text ?? '')
      : options.mode === 'current'
        ? String(current)
        : options.mode,
  );
  params.set('order', revision.order);
  for (const key of ['before', 'after', 'review'] as const) {
    if (options[key]) params.set(key, '1');
    else params.delete(key);
  }
}

export function scheduleURL(
  options: Options,
  revision: Revision,
  current: number,
  doc: string,
  remember: (revision: Revision) => void,
) {
  const hash = location.hash;
  remember({ ...revision, draft: { hash, options, current } });
  const timer = window.setTimeout(() => {
    if (location.hash === hash) updateURL(options, revision, current, doc);
  }, 100);
  return () => window.clearTimeout(timer);
}

export function updateURL(options: Options, revision: Revision, current: number, doc: string) {
  const path = '#doc/' + doc + '/export';
  if (location.hash.split('?')[0] !== path) return;
  const params = new URLSearchParams(location.hash.split('?')[1]);
  setParams(params, options, revision, current);
  const hash = path + '?' + params.toString().replaceAll('%2C', ',');
  if (location.hash === hash) return;
  try {
    history.replaceState(history.state, '', hash);
  } catch {
    // A history rate limit must not block navigation to PDF tools.
  }
}
