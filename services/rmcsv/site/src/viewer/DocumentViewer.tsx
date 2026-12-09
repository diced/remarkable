import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { ComponentPropsWithoutRef, KeyboardEvent } from 'react';
import { parseJSON } from '../protocol/transport';
import { Icon } from '../components/Icon';
import type { Download, Library, LibraryDocument } from '../library/types';
import { documentPages, thumbnailBlob, type Page } from './pages';

const railSize = 9;
type Position = { id: string; index: number };
type ViewerProps = { library: Library; documentID: string; back: () => void; download: Download };
type ReaderPageProps = Omit<ViewerProps, 'documentID'> & {
  doc: LibraryDocument;
  recall: () => Position | undefined;
  remember: (position: Position) => void;
};
const positions = new WeakMap<Library, Map<string, Position>>();
let preferredZoom = 'fit';
let preferredRail = false;

function usePagePreviews(library: Library, documentID: string, paths: string[]) {
  const cache = useRef(new Map<string, string>());
  const [frames, setFrames] = useState(new Map<string, string | null>());
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    const urls = cache.current;
    return () => {
      for (const url of urls.values()) URL.revokeObjectURL(url);
      urls.clear();
    };
  }, []);

  useEffect(() => {
    const stop = new AbortController();
    const { signal } = stop;
    const urls = cache.current;
    const visible = new Map<string, string | null>();
    for (const path of paths) {
      const url = urls.get(path);
      if (url) {
        urls.delete(path);
        urls.set(path, url);
        visible.set(path, url);
      }
    }
    // The current page comes first. Sequential reads bound the memory and relay
    // traffic used by the thumbnail rail, even on very long documents.
    async function load() {
      for (const path of paths) {
        if (signal.aborted) return;
        if (visible.has(path)) continue;
        try {
          const bytes = await library.readFile(documentID, path, 4 << 20, signal);
          try {
            signal.throwIfAborted();
            const url = URL.createObjectURL(thumbnailBlob(bytes));
            urls.set(path, url);
            visible.set(path, url);
          } finally {
            bytes.fill(0);
          }
          while (urls.size > railSize * 2 + 2) {
            const oldest = urls.entries().next();
            if (oldest.done) break;
            URL.revokeObjectURL(oldest.value[1]);
            urls.delete(oldest.value[0]);
          }
        } catch {
          if (signal.aborted) return;
          visible.set(path, null);
        }
        setFrames(new Map([...urls, ...visible]));
      }
    }
    load();
    return () => stop.abort();
  }, [library, documentID, paths, attempt]);

  function retry(path: string) {
    const url = cache.current.get(path);
    if (url) URL.revokeObjectURL(url);
    cache.current.delete(path);
    setFrames((previous) => {
      const next = new Map(previous);
      next.delete(path);
      return next;
    });
    setAttempt((n) => n + 1);
  }
  return { frames, retry };
}

function ToolButton({ label, children, ...props }: ComponentPropsWithoutRef<'button'> & { label: string }) {
  return (
    <button type='button' className='rd-icon' title={label} aria-label={label} {...props}>
      {children}
    </button>
  );
}

function ReaderPage({ library, doc, back, download, recall, remember }: ReaderPageProps) {
  const section = useRef<HTMLElement>(null);
  const stage = useRef<HTMLElement>(null);
  const rail = useRef<HTMLElement>(null);
  const [pages, setPages] = useState<Page[]>([]);
  const [openError, setOpenError] = useState('');
  const [openAttempt, setOpenAttempt] = useState(0);
  const [selected, setSelected] = useState(0);
  const [first, setFirst] = useState(0);
  const [railVisible, showRail] = useState(preferredRail);
  const [zoom, setZoom] = useState(preferredZoom);
  const [full, setFull] = useState(() => Boolean(document.fullscreenEnabled));
  const [broken, setBroken] = useState<string | null>(null);
  const paths = useMemo(() => library.files(doc.id), [library, doc.id]);
  const originals = useMemo(
    () => ({
      pdf: paths.includes(doc.id + '.pdf'),
      epub: paths.includes(doc.id + '.epub'),
    }),
    [paths, doc.id],
  );

  useEffect(() => {
    document.title = doc.title;
    stage.current?.focus({ preventScroll: true });
  }, [doc.title]);

  useEffect(() => {
    const stop = new AbortController();
    async function load() {
      try {
        const bytes = await library.readFile(doc.id, doc.id + '.content', 16 << 20, stop.signal);
        try {
          stop.signal.throwIfAborted();
          const list = documentPages(parseJSON(bytes), doc.id, paths);
          const position = recall();
          const found = position ? list.findIndex((page) => page.id === position.id) : -1;
          const index = found < 0 ? Math.min(position?.index || 0, Math.max(0, list.length - 1)) : found;
          if (list.length) remember({ id: list[index].id, index });
          setSelected(index);
          setFirst(Math.floor(index / railSize) * railSize);
          setPages(list);
          setOpenError(list.length ? '' : 'No pages listed in this document.');
        } finally {
          bytes.fill(0);
        }
      } catch (error) {
        if (!stop.signal.aborted)
          setOpenError(error instanceof Error ? error.message : 'Could not open this document.');
      }
    }
    load();
    return () => stop.abort();
  }, [library, doc.id, paths, recall, remember, openAttempt]);

  const page = pages[selected];
  const showThumbnails = railVisible && pages.length > 1;
  const visiblePaths = useMemo(() => {
    const paths = new Set<string>();
    if (page?.thumbnail) paths.add(page.thumbnail);
    if (showThumbnails) {
      for (const p of pages.slice(first, first + railSize)) if (p.thumbnail) paths.add(p.thumbnail);
    }
    return [...paths];
  }, [page, pages, first, showThumbnails]);
  const { frames, retry } = usePagePreviews(library, doc.id, visiblePaths);
  const src = page?.thumbnail ? frames.get(page.thumbnail) : undefined;
  const displayFailed = src && broken === src;

  function go(index: number) {
    if (!pages.length) return;
    const next = Math.max(0, Math.min(index, pages.length - 1));
    if (next !== selected && stage.current) stage.current.scrollTop = 0;
    setSelected(next);
    setFirst(Math.floor(next / railSize) * railSize);
    remember({ id: pages[next].id, index: next });
  }
  function submitPage(input: HTMLInputElement) {
    const n = Number(input.value);
    if (!Number.isSafeInteger(n) || n < 1) input.value = String(selected + 1);
    else {
      input.value = String(Math.min(n, pages.length));
      go(n - 1);
    }
  }
  function handleKeys(event: KeyboardEvent<HTMLElement>) {
    if (
      event.nativeEvent.isComposing ||
      event.ctrlKey ||
      event.metaKey ||
      event.altKey ||
      (event.target instanceof Element &&
        event.target.closest('input, select, textarea, [contenteditable="true"]'))
    )
      return;
    const steps: Record<string, number> = {
      ArrowRight: selected + 1,
      ArrowLeft: selected - 1,
      PageDown: selected + 1,
      PageUp: selected - 1,
      Home: 0,
      End: pages.length - 1,
    };
    if (Object.hasOwn(steps, event.key) && pages.length) {
      event.preventDefault();
      go(steps[event.key]);
    }
  }
  function shiftRail(delta: number) {
    setFirst(first + delta);
    if (rail.current) {
      rail.current.scrollTop = 0;
      rail.current.focus();
    }
  }
  function toggleRail() {
    preferredRail = !railVisible;
    showRail(preferredRail);
    setFirst(Math.floor(selected / railSize) * railSize);
  }
  async function fullscreen() {
    try {
      const reader = section.current;
      if (!reader) return;
      if (document.fullscreenElement === reader) await document.exitFullscreen();
      else await reader.requestFullscreen();
    } catch {
      setFull(false);
    }
  }

  let message = '';
  if (!page) message = openError || 'Opening document…';
  else if (!page.thumbnail) message = 'No tablet preview for this page.';
  else if (src === null) message = 'Could not verify or load this page preview.';
  else if (displayFailed) message = 'This tablet preview could not be displayed.';
  else if (!src) message = 'Opening page…';

  return (
    <section id='viewer' className='rd-reader' ref={section} onKeyDown={handleKeys}>
      <div className='rd-header'>
        <ToolButton label='Back to files' className='rd-icon rd-back' onClick={back}>
          <Icon name='chevron-left' />
        </ToolButton>
        <h1 className='rd-heading' title={doc.title}>
          {doc.title}
        </h1>
        {page && (
          <fieldset className='rd-toolbar' aria-label='Reading controls'>
            {pages.length > 1 && (
              <ToolButton label='Page thumbnails' aria-pressed={showThumbnails} onClick={toggleRail}>
                <svg viewBox='0 0 24 24' aria-hidden='true'>
                  <rect x='3' y='3' width='18' height='18' rx='2' />
                  <path d='M9 3v18' />
                </svg>
              </ToolButton>
            )}
            <ToolButton label='Previous page' disabled={selected === 0} onClick={() => go(selected - 1)}>
              <Icon name='chevron-left' />
            </ToolButton>
            <form
              className='rd-pager'
              onSubmit={(e) => {
                e.preventDefault();
                const input = e.currentTarget.elements.namedItem('page');
                if (input instanceof HTMLInputElement) submitPage(input);
                stage.current?.focus({ preventScroll: true });
              }}
            >
              <input
                key={selected}
                name='page'
                type='text'
                inputMode='numeric'
                pattern='[0-9]+'
                size={3}
                autoComplete='off'
                aria-label='Page number'
                defaultValue={selected + 1}
                onFocus={(e) => e.target.select()}
                onBlur={(e) => {
                  if (e.target.value !== String(selected + 1)) submitPage(e.target);
                }}
              />
              <span className='rd-count'>/ {pages.length}</span>
            </form>
            <ToolButton
              label='Next page'
              disabled={selected === pages.length - 1}
              onClick={() => go(selected + 1)}
            >
              <Icon name='chevron-right' />
            </ToolButton>
            <select
              aria-label='Zoom'
              value={zoom}
              onChange={(e) => {
                preferredZoom = e.target.value;
                setZoom(preferredZoom);
              }}
            >
              <option value='fit'>Fit page</option>
              <option value='width'>Fit width</option>
            </select>
            {full && (
              <ToolButton label='Fullscreen' onClick={fullscreen}>
                <svg viewBox='0 0 24 24' aria-hidden='true'>
                  <path d='M8 3H3v5m13-5h5v5M3 16v5h5m13-5v5h-5' />
                </svg>
              </ToolButton>
            )}
          </fieldset>
        )}
        <div className='rd-actions'>
          {originals.pdf && (
            <button className='rd-button' onClick={() => download(doc, true)}>
              Original PDF
            </button>
          )}
          {originals.epub && (
            <button className='rd-button' onClick={() => download(doc, 'epub')}>
              Original EPUB
            </button>
          )}
          <button className='rd-button' title='Export native .rmdoc' onClick={() => download(doc, false)}>
            Export .rmdoc
          </button>
        </div>
      </div>
      <div className='rd-body'>
        {showThumbnails && (
          <aside className='rd-rail' ref={rail} tabIndex={-1} aria-label='Page thumbnails'>
            {first > 0 && (
              <button className='rd-rail-group' onClick={() => shiftRail(-railSize)}>
                ‹ Earlier
              </button>
            )}
            {pages.slice(first, first + railSize).map((p, offset) => {
              const i = first + offset;
              const url = p.thumbnail ? frames.get(p.thumbnail) : undefined;
              return (
                <button
                  key={i}
                  className='rd-rail-item'
                  aria-label={'Go to page ' + (i + 1)}
                  aria-current={i === selected ? 'page' : undefined}
                  onClick={() => {
                    go(i);
                    stage.current?.focus({ preventScroll: true });
                  }}
                >
                  <span className='rd-thumb' aria-hidden='true'>
                    {url && <img alt='' src={url} />}
                  </span>
                  <span>{i + 1}</span>
                </button>
              );
            })}
            {first + railSize < pages.length && (
              <button className='rd-rail-group' onClick={() => shiftRail(railSize)}>
                More ›
              </button>
            )}
          </aside>
        )}
        <section className='rd-stage' ref={stage} tabIndex={-1} aria-label='Document page' data-zoom={zoom}>
          {message ? (
            <div className='rd-message'>
              <output>{message}</output>
              {((openError && openError !== 'No pages listed in this document.') ||
                src === null ||
                displayFailed) && (
                <div>
                  <button
                    className='rd-button'
                    onClick={() => {
                      if (openError) {
                        setOpenError('');
                        setOpenAttempt((n) => n + 1);
                      } else if (page?.thumbnail) {
                        setBroken(null);
                        retry(page.thumbnail);
                      }
                    }}
                  >
                    Try again
                  </button>
                </div>
              )}
            </div>
          ) : (
            <img
              className='rd-sheet'
              alt={'Page ' + (selected + 1) + ' of ' + pages.length}
              src={src ?? undefined}
              onError={() => setBroken(src ?? null)}
            />
          )}
        </section>
      </div>
    </section>
  );
}

export function DocumentViewer({ library, documentID, back, download }: ViewerProps) {
  const doc = library.docs.get(documentID);
  const previous = useRef<{ vault: string; documentID: string; position: Position } | null>(null);
  const vault = library.head.vault;
  const recall = useCallback(() => {
    const prior = previous.current;
    return prior?.vault === vault && prior.documentID === documentID
      ? prior.position
      : positions.get(library)?.get(documentID);
  }, [library, documentID, vault]);

  const remember = useCallback(
    (position: Position) => {
      previous.current = { vault, documentID, position };
      let saved = positions.get(library);
      if (!saved) {
        saved = new Map();
        positions.set(library, saved);
      }
      saved.set(documentID, position);
    },
    [library, documentID, vault],
  );
  if (!doc || doc.kind === 'folder') return null;
  return (
    <ReaderPage
      key={vault + '/' + library.head.signature + '/' + documentID}
      library={library}
      doc={doc}
      back={back}
      download={download}
      recall={recall}
      remember={remember}
    />
  );
}
