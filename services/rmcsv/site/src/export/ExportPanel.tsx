import { useEffect, useRef, useState, useCallback } from 'react';
import type { Library } from '../library/types';
import { openDocument } from '../render/pages';
import {
  exportDocument,
  type RenderedDocument,
  type ExportFormat,
  type ExportResult,
} from './documentExport';
import { PageSelection, selectedPages, withPageContext } from './selection';
import './export.css';

type Props = {
  library: Library;
  documentID: string;
  currentPage: number;
  sessionSignal: AbortSignal;
  requireCurrent: () => Promise<void>;
  onClose: () => void;
  onTools?: () => void;
};
type Mode = 'current' | 'all' | 'picked' | 'range' | 'annotated';
type Options = {
  format: ExportFormat;
  mode: Mode;
  text: string;
  before: boolean;
  after: boolean;
  review: boolean;
};
type Revision = { order: string; ids: string[] };
const initial: Options = {
  format: 'pdf',
  mode: 'current',
  text: '',
  before: false,
  after: false,
  review: false,
};
const formats: Record<ExportFormat, string> = {
  pdf: 'Combined PDF',
  zip: 'Individual PDFs in a ZIP',
  png: 'PNG images',
  svg: 'SVG images',
  rmdoc: 'Original .rmdoc',
  'original-pdf': 'Original PDF',
  epub: 'Original EPUB',
};
const errorText = (err: unknown) =>
  err instanceof Error ? err.message : 'The document could not be opened.';
const displayPage = (value: number, count: number) => Math.max(1, Math.min(value, count || 1));

function fromURL(next: Revision, previous?: Revision) {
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

function updateURL(options: Options, revision: Revision, current: number, doc: string) {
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

function save(blob: Blob, filename: string) {
  const url = URL.createObjectURL(blob),
    link = document.createElement('a');
  try {
    link.href = url;
    link.download = filename;
    document.body.append(link);
    link.click();
  } finally {
    link.remove();
    setTimeout(() => URL.revokeObjectURL(url), 30000);
  }
}

function PageGrid({
  book,
  first,
  selected,
  toggle,
  signal,
  disabled,
}: {
  book: RenderedDocument;
  first: number;
  selected: PageSelection;
  toggle: (n: number, shift: boolean) => void;
  signal: AbortSignal;
  disabled: boolean;
}) {
  const tiles = useRef<HTMLDivElement>(null);
  const count = Math.min(12, book.pages.length - first);
  useEffect(() => {
    const cancel = new AbortController(),
      active = AbortSignal.any([signal, cancel.signal]);
    const container = tiles.current;
    const urls: string[] = [];
    void (async () => {
      for (let i = 0; container && i < count; ++i) {
        try {
          const blob = await book.thumbnail(first + i, active);
          if (active.aborted) return;
          const img = container.querySelector<HTMLImageElement>('img[data-preview="' + (first + i) + '"]');
          if (blob && img) {
            const url = URL.createObjectURL(blob);
            urls.push(url);
            img.src = url;
            img.hidden = false;
          }
        } catch {
          if (active.aborted) return;
        }
      }
    })();
    return () => {
      cancel.abort();
      for (const u of urls) URL.revokeObjectURL(u);
    };
  }, [book, count, first, signal]);
  return (
    <div className='export-grid' ref={tiles}>
      {Array.from({ length: Math.max(0, count) }, (_, offset) => {
        const index = first + offset,
          n = index + 1;
        return (
          <button
            key={book.pages[index].id + '-' + index}
            type='button'
            aria-pressed={selected.has(n)}
            disabled={disabled}
            onClick={(e) => toggle(n, e.shiftKey)}
            aria-label={'Page ' + n}
          >
            <span className='export-preview'>
              <img alt='' hidden data-preview={index} />
            </span>
            <span>Page {n}</span>
          </button>
        );
      })}
    </div>
  );
}

export function ExportPanel(props: Props) {
  const revision = useRef<Revision | undefined>(undefined);
  const remember = useCallback((next: Revision) => {
    const previous = revision.current;
    revision.current = next;
    return previous;
  }, []);
  const [retry, setRetry] = useState(0);
  return (
    <DocumentExport
      key={[props.documentID, props.library.head.signature, props.currentPage, retry].join('/')}
      {...props}
      remember={remember}
      onRetry={() => setRetry((x) => x + 1)}
    />
  );
}

function DocumentExport({
  remember,
  onRetry,
  library,
  documentID,
  currentPage,
  sessionSignal,
  requireCurrent,
  onClose,
  onTools,
}: Props & { remember: (value: Revision) => Revision | undefined; onRetry: () => void }) {
  const doc = library.docs.get(documentID);
  const [options, setOptions] = useState<Options>(initial);
  const [source, setSource] = useState<{ book: RenderedDocument; revision: Revision } | null>(null);
  const [loading, setLoading] = useState(true),
    [notice, setNotice] = useState(''),
    [loadError, setLoadError] = useState('');
  const [busy, setBusy] = useState(false),
    [downloaded, setDownloaded] = useState(false),
    [group, setGroup] = useState(0);
  const anchor = useRef<number | undefined>(undefined),
    running = useRef<AbortController | null>(null),
    cached = useRef<ExportResult | null>(null);
  const [marked, setMarked] = useState<{ source: RenderedDocument; pages: number[]; error: string } | null>(
    null,
  );
  useEffect(() => {
    const stop = new AbortController(),
      signal = AbortSignal.any([stop.signal, sessionSignal]);
    let opened: RenderedDocument | undefined;
    if (doc)
      void (async () => {
        try {
          opened = await openDocument(library, doc, signal);
          if (signal.aborted) {
            opened.close();
            return;
          }
          const ids = opened.pages.map((p) => p.id);
          // Without unique stable sheet IDs only the signed revision identifies the selection.
          const stable = ids.every((id) => /^[a-f0-9-]{36}$/i.test(id)) && new Set(ids).size === ids.length;
          const data = new TextEncoder().encode(JSON.stringify(ids));
          const hash = stable
            ? Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256', data)), (v) =>
                v.toString(16).padStart(2, '0'),
              ).join('')
            : library.head.manifest;
          signal.throwIfAborted();
          const fresh = { order: hash, ids };
          const previous = remember(fresh);
          setOptions(fromURL(fresh, stable ? previous : undefined));
          setSource({ book: opened, revision: fresh });
          setGroup(Math.floor((displayPage(currentPage || opened.initialPage + 1, ids.length) - 1) / 12));
        } catch (error) {
          if (!signal.aborted) setLoadError(errorText(error));
        } finally {
          if (!signal.aborted) setLoading(false);
        }
      })();
    return () => {
      stop.abort();
      const job = running.current;
      running.current = null;
      job?.abort();
      cached.current = null;
      opened?.close();
    };
  }, [library, doc, sessionSignal, remember, currentPage]);
  const current = displayPage(
    currentPage || (source?.book.initialPage ?? 0) + 1,
    source?.book.pages.length ?? 1,
  );
  useEffect(() => {
    if (!source) return;
    const timer = window.setTimeout(() => {
      try {
        updateURL(options, source.revision, current, documentID);
      } catch {
        /* Browser history can be rate limited. */
      }
    }, 100);
    return () => clearTimeout(timer);
  }, [options, source, current, documentID]);

  const count = source?.book.pages.length ?? 0;
  const whole = ['rmdoc', 'epub', 'original-pdf'].includes(options.format);
  const scan = !!source && !whole && options.mode === 'annotated';
  useEffect(() => {
    if (!source || !scan) return;
    const stop = new AbortController(),
      signal = AbortSignal.any([stop.signal, sessionSignal]);
    void (async () => {
      const pages: number[] = [];
      try {
        for (const [i, page] of source.book.pages.entries()) {
          signal.throwIfAborted();
          if (page.annotated && (await source.book.hasAnnotations(i, signal))) pages.push(i + 1);
        }
        signal.throwIfAborted();
        setMarked({ source: source.book, pages, error: '' });
      } catch (error) {
        if (!signal.aborted) setMarked({ source: source.book, pages: [], error: errorText(error) });
      }
    })();
    return () => stop.abort();
  }, [source, scan, sessionSignal]);
  const verified = source && marked?.source === source.book ? marked : null;
  let selection: PageSelection | null;
  if (options.mode === 'annotated') {
    const text = withPageContext(verified?.pages ?? [], count, options.before, options.after).join(',');
    selection = selectedPages(text, count) ?? PageSelection.empty;
  } else {
    const spec = options.mode === 'current' ? String(current) : options.mode === 'all' ? 'all' : options.text;
    selection = selectedPages(spec, count);
  }
  function change(patch: Partial<Options>) {
    cached.current = null;
    setDownloaded(false);
    setNotice('');
    setOptions((x) => ({ ...x, review: false, ...patch }));
  }
  async function start() {
    if (!doc || running.current || (!whole && (!selection?.size || options.review))) return;
    const cancel = new AbortController();
    running.current = cancel;
    const signal = AbortSignal.any([sessionSignal, cancel.signal]);
    setBusy(true);
    try {
      await requireCurrent();
      signal.throwIfAborted();
      if (!cached.current) {
        setNotice('Preparing download…');
        const prepared = await exportDocument(
          library,
          doc,
          source?.book ?? null,
          options.format,
          [...(selection ?? [])],
          signal,
          (done, total) => {
            if (!signal.aborted) setNotice('Preparing page ' + done + ' of ' + total + '…');
          },
        );
        signal.throwIfAborted();
        if (running.current !== cancel) return;
        cached.current = prepared;
      }
      await requireCurrent();
      signal.throwIfAborted();
      const result = cached.current;
      save(result.blob, result.filename);
      setDownloaded(true);
      setNotice(['Download ready.', ...result.warnings].join(' '));
    } catch (error) {
      if (!sessionSignal.aborted && running.current === cancel)
        setNotice(cancel.signal.aborted ? 'Download cancelled.' : errorText(error));
    } finally {
      if (running.current === cancel) {
        running.current = null;
        setBusy(false);
      }
    }
  }
  const available = doc ? library.files(doc.id) : [];
  return (
    <section className='export-panel' aria-label='Export document'>
      <header className='export-header'>
        <button className='workspace-button' type='button' onClick={onClose}>
          Back to reader
        </button>
        <h1>Export</h1>
        <span>{doc?.title}</span>
        {onTools && (
          <button className='workspace-button' type='button' disabled={busy} onClick={onTools}>
            PDF tools
          </button>
        )}
      </header>
      <div className='export-controls'>
        <label>
          Format
          <select
            value={options.format}
            disabled={busy}
            onChange={(e) => change({ format: e.target.value as ExportFormat })}
          >
            {Object.entries(formats)
              .filter(([key]) =>
                key === 'epub'
                  ? available.includes(documentID + '.epub')
                  : key === 'original-pdf'
                    ? available.includes(documentID + '.pdf')
                    : true,
              )
              .map(([key, label]) => (
                <option key={key} value={key}>
                  {label}
                </option>
              ))}
          </select>
        </label>
        {!whole && (
          <>
            <label>
              Pages
              <select
                disabled={busy}
                value={options.mode}
                onChange={(e) => change({ mode: e.target.value as Mode, text: selection?.toText() ?? '' })}
              >
                <option value='current'>Current page</option>
                <option value='all'>All pages</option>
                <option value='range'>Page range</option>
                <option value='picked'>Picked pages</option>
                <option value='annotated'>Annotated pages</option>
              </select>
            </label>
            {options.mode === 'range' && (
              <label>
                Page range
                <input
                  value={options.text}
                  maxLength={120000}
                  disabled={busy}
                  placeholder='1, 3–7, 9'
                  aria-invalid={!!options.text && !selection}
                  onChange={(e) => change({ text: e.target.value })}
                />
              </label>
            )}
            {options.mode === 'annotated' &&
              (['before', 'after'] as const).map((k) => (
                <label key={k} className='export-check'>
                  <input
                    type='checkbox'
                    checked={options[k]}
                    disabled={busy}
                    onChange={(e) => change({ [k]: e.target.checked })}
                  />
                  Page {k}
                </label>
              ))}
          </>
        )}
      </div>
      {loading && !whole && <output>Opening document…</output>}
      {loadError && !whole && (
        <p role='alert'>
          {loadError}{' '}
          <button type='button' className='workspace-button' onClick={onRetry}>
            Retry
          </button>
        </p>
      )}
      {!whole && source && (
        <>
          <PageGrid
            key={group + '-' + source.revision.order}
            book={source.book}
            first={group * 12}
            selected={selection ?? PageSelection.empty}
            signal={sessionSignal}
            disabled={busy}
            toggle={(n, shift) => {
              const next = (selection ?? PageSelection.empty).toggle(n, shift ? (anchor.current ?? n) : n);
              anchor.current = n;
              change({ mode: 'picked', text: next.toText() });
            }}
          />
          {count > 12 && (
            <nav className='export-paging' aria-label='Preview pages'>
              <button
                type='button'
                className='workspace-button'
                disabled={group === 0}
                onClick={() => setGroup((n) => n - 1)}
              >
                Previous
              </button>
              <span>
                {group * 12 + 1}–{Math.min(count, (group + 1) * 12)} of {count}
              </span>
              <button
                type='button'
                className='workspace-button'
                disabled={(group + 1) * 12 >= count}
                onClick={() => setGroup((n) => n + 1)}
              >
                Next
              </button>
            </nav>
          )}
        </>
      )}
      <footer className='export-footer'>
        {!whole && (
          <span>
            {scan && !verified
              ? 'Checking pages for annotations…'
              : scan && verified?.error
                ? verified.error
                : options.review
                  ? 'The page order changed. Review your selection.'
                  : options.mode === 'range' && options.text && !selection
                    ? 'Enter valid page numbers or ranges.'
                    : (selection?.size ?? 0) + ' selected'}
          </span>
        )}
        {!whole && options.review && !!selection?.size && (
          <button className='workspace-button' type='button' onClick={() => change({})}>
            Use remaining pages
          </button>
        )}
        <button
          className='workspace-button'
          type='button'
          disabled={!doc || busy || (!whole && (!source || !selection?.size || options.review))}
          onClick={() => void start()}
        >
          {downloaded ? 'Download again' : 'Download'}
        </button>
        {busy && (
          <button className='workspace-button' type='button' onClick={() => running.current?.abort()}>
            Cancel
          </button>
        )}
        <output aria-live='polite'>{notice}</output>
      </footer>
    </section>
  );
}
