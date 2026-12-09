import type { ExportFormat } from './documentExport';
import { selectedPages } from './selection';
export type Mode = 'current' | 'all' | 'picked' | 'range' | 'annotated';
export type Options = {
  format: ExportFormat;
  mode: Mode;
  text: string;
  before: boolean;
  after: boolean;
  review: boolean;
};
export type Revision = { order: string; ids: string[] };
export const initial: Options = {
  format: 'pdf',
  mode: 'current',
  text: '',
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

export function fromURL(next: Revision, previous?: Revision) {
  const search = new URLSearchParams(location.hash.split('?')[1]);
  const format = search.get('format') ?? '';
  const selection = search.get('pages') ?? '';
  const mode: Mode =
    selection === 'all'
      ? 'all'
      : selection === 'annotated'
        ? 'annotated'
        : search.get('mode') === 'current'
          ? 'current'
          : search.get('mode') === 'range'
            ? 'range'
            : selection
              ? 'picked'
              : 'current';
  const options: Options = {
    ...initial,
    format: Object.hasOwn(formats, format) ? (format as ExportFormat) : 'pdf',
    mode,
    text: selection.slice(0, 120000),
    before: search.get('before') === '1',
    after: search.get('after') === '1',
    review: search.get('review') === '1',
  };
  const oldOrder = search.get('order');
  if (oldOrder && oldOrder !== next.order && !['all', 'annotated'].includes(mode)) {
    const old = previous?.order === oldOrder ? selectedPages(selection, previous.ids.length) : null;
    const remapped = previous && old ? old.remap(previous.ids, next.ids) : null;
    options.text = remapped?.toText() ?? '';
    options.review = !remapped || remapped.size !== old?.size;
    options.mode = 'picked';
  }
  return options;
}

export function updateURL(options: Options, revision: Revision, current: number, doc: string) {
  const path = '#doc/' + doc + '/export';
  if (location.hash.split('?')[0] !== path) return;
  const params = new URLSearchParams(location.hash.split('?')[1]);
  params.set('page', String(current));
  params.set('format', options.format);
  params.set('mode', options.mode);
  params.set(
    'pages',
    options.mode === 'range' || options.mode === 'picked'
      ? options.text
      : options.mode === 'current'
        ? String(current)
        : options.mode,
  );
  params.set('order', revision.order);
  for (const key of ['before', 'after', 'review'] as const) {
    if (options[key]) params.set(key, '1');
    else params.delete(key);
  }
  const hash = path + '?' + params.toString().replaceAll('%2C', ',');
  if (location.hash !== hash) history.replaceState(history.state, '', hash);
}
