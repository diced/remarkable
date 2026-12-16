import {
  useMemo,
  useEffect,
  useRef,
  useState,
  type ComponentPropsWithoutRef,
  type KeyboardEvent,
} from 'react';
import { ArrowLeft, ChevronLeft, ChevronRight, PanelLeft, Maximize2 } from 'lucide-react';

import { Button } from '@/components/ui/button';

import type { Library, LibraryDocument } from '../library/types';
import CollectPage from '../pdf-tools/CollectPage';

import { useReaderDocument } from './useReaderDocument';
import ContinuousPages, { type PageNavigation } from './ContinuousPages';
import { PageRail } from './PageRail';
import type { Zoom } from './pageLayout';
import { preference, save } from './preferences';

const scales = [0.5, 0.75, 1, 1.25, 1.5, 2, 3];
interface ViewerProps {
  library: Library;
  documentID: string;
  sheet: string | null;
  back: () => void;
  onExport: (page: number) => void;
  onTools: (page: number, files: File[], collection?: boolean) => void;
}
function ReaderIconButton({
  label,
  children,
  ...props
}: ComponentPropsWithoutRef<'button'> & { label: string }) {
  return (
    <Button variant='ghost' size='icon' type='button' title={label} aria-label={label} {...props}>
      {children}
    </Button>
  );
}
function Reader({
  library,
  doc,
  sheet,
  back,
  onExport,
  onTools,
}: Omit<ViewerProps, 'documentID'> & { doc: LibraryDocument }) {
  const root = useRef<HTMLElement>(null),
    stage = useRef<HTMLElement>(null),
    navigation = useRef<PageNavigation>(null);
  const { book, page, setPage, restored, savePosition, error, setError, reload } = useReaderDocument(
    library,
    doc,
    sheet,
  );
  const [rail, showRail] = useState(() => preference('thumbnails') === 'true');
  const [zoom, setZoom] = useState<Zoom>(() => {
    const z = preference('zoom');
    return z === 'width' || z === 'fit' ? z : scales.includes(Number(z)) ? Number(z) : 'fit';
  });
  const [full, setFull] = useState(false);
  const count = book?.pages.length ?? 0;
  const collected = useMemo(
    () => ({
      id: doc.id,
      name: doc.title,
      pages: book?.pages ?? [],
    }),
    [doc.id, doc.title, book],
  );
  function go(n: number) {
    if (n >= 1 && n <= count) navigation.current?.jump(n);
  }
  useEffect(() => {
    stage.current?.focus({ preventScroll: true });
  }, []);
  useEffect(() => {
    const change = () => setFull(document.fullscreenElement === root.current);
    document.addEventListener('fullscreenchange', change);
    return () => document.removeEventListener('fullscreenchange', change);
  }, []);
  function changeZoom(z: Zoom) {
    setZoom(z);
    save('zoom', String(z));
  }
  function advanceZoom(direction: number) {
    const value = navigation.current?.zoomLevel() ?? 1;
    const next = direction > 0 ? scales.find((x) => x > value) : scales.filter((x) => x < value).at(-1);
    if (next) changeZoom(next);
  }
  async function fullscreen() {
    try {
      if (full) await document.exitFullscreen();
      else await root.current?.requestFullscreen();
    } catch {
      setError('Fullscreen is unavailable in this browser.');
    }
  }
  function keys(e: KeyboardEvent) {
    if (
      !count ||
      e.defaultPrevented ||
      e.nativeEvent.isComposing ||
      e.ctrlKey ||
      e.altKey ||
      e.metaKey ||
      (e.target instanceof Element &&
        e.target.closest('input,select,textarea,[contenteditable=true],dialog[open],[popover]'))
    )
      return;
    switch (e.key) {
      case 'ArrowLeft':
        go(page - 1);
        break;
      case 'ArrowRight':
        go(page + 1);
        break;
      case 'Home':
        go(1);
        break;
      case 'End':
        go(count);
        break;
      case 'PageUp':
      case 'PageDown':
        if (stage.current)
          stage.current.scrollBy(0, (e.key === 'PageDown' ? 1 : -1) * stage.current.clientHeight * 0.85);
        break;
      case '0':
        changeZoom('fit');
        break;
      case '+':
      case '=':
        advanceZoom(1);
        break;
      case '-':
        advanceZoom(-1);
        break;
      case 'f':
        if (document.fullscreenEnabled) void fullscreen();
        break;
      default:
        return;
    }
    e.preventDefault();
  }
  return (
    <section className='rd-reader' id='viewer' ref={root} onKeyDown={keys}>
      <header className='rd-header'>
        <ReaderIconButton label='Back to files' className='rd-back' onClick={back}>
          <ArrowLeft />
        </ReaderIconButton>
        <h1 className='rd-heading' title={doc.title}>
          {doc.title}
        </h1>
        {book && count > 0 && (
          <fieldset className='rd-toolbar' aria-label='Reading controls'>
            {count > 1 && (
              <div className='rd-control-group'>
                <ReaderIconButton
                  label='Page thumbnails'
                  aria-pressed={rail}
                  onClick={() => {
                    save('thumbnails', String(!rail));
                    showRail(!rail);
                  }}
                >
                  <PanelLeft />
                </ReaderIconButton>
                <ReaderIconButton label='Previous page' disabled={page === 1} onClick={() => go(page - 1)}>
                  <ChevronLeft />
                </ReaderIconButton>
                <label className='rd-pager'>
                  <input
                    key={page}
                    aria-label='Page number'
                    type='text'
                    inputMode='numeric'
                    autoComplete='off'
                    defaultValue={page}
                    onFocus={(e) => e.currentTarget.select()}
                    onBlur={(e) => {
                      const input = e.currentTarget;
                      const value = input.value.trim();
                      input.value = String(page);
                      if (/^\d+$/.test(value) && Number(value) !== page) go(Number(value));
                    }}
                    onKeyDown={(e) => {
                      if (e.nativeEvent.isComposing || (e.key !== 'Escape' && e.key !== 'Enter')) return;
                      e.preventDefault();
                      if (e.key === 'Escape') e.currentTarget.value = String(page);
                      stage.current?.focus({ preventScroll: true });
                    }}
                  />
                  <span>of {count}</span>
                </label>
                <ReaderIconButton label='Next page' disabled={page === count} onClick={() => go(page + 1)}>
                  <ChevronRight />
                </ReaderIconButton>
              </div>
            )}
            <div className='rd-control-group'>
              {!doc.trash && (
                <CollectPage
                  session={library}
                  doc={collected}
                  page={page}
                  jump={(n) => {
                    go(n);
                    stage.current?.focus({ preventScroll: true });
                  }}
                  open={() => onTools(page, [], true)}
                />
              )}
              <select
                aria-label='Zoom'
                value={zoom}
                onChange={(e) => {
                  const v = e.currentTarget.value;
                  changeZoom(v === 'fit' || v === 'width' ? v : Number(v));
                }}
              >
                <option value='fit'>Fit page</option>
                <option value='width'>Fit width</option>
                {scales.map((s) => (
                  <option key={s} value={s}>
                    {s * 100}%
                  </option>
                ))}
              </select>
              {document.fullscreenEnabled && (
                <ReaderIconButton label={full ? 'Exit fullscreen' : 'Fullscreen'} onClick={fullscreen}>
                  <Maximize2 />
                </ReaderIconButton>
              )}
            </div>
          </fieldset>
        )}
        <div className='rd-actions'>
          <Button variant='outline' onClick={() => onExport(page)}>
            Export
          </Button>
        </div>
      </header>
      <div className='rd-body'>
        {book && count > 1 && rail && <PageRail doc={book} current={page} choose={go} />}
        <section className='rd-stage' ref={stage} aria-label='Document pages' tabIndex={-1}>
          <div
            className='rd-drop-area'
            onDragOver={(e) => {
              if (!e.dataTransfer.types.includes('Files')) return;
              e.preventDefault();
              e.dataTransfer.dropEffect = book && !doc.trash ? 'copy' : 'none';
            }}
            onDrop={(e) => {
              const files = Array.from(e.dataTransfer.files);
              if (!files.length) return;
              e.preventDefault();
              if (!book || doc.trash) return;
              if (files.every((f) => f.type === 'application/pdf' || /\.pdf$/i.test(f.name)))
                onTools(page, files);
              else setError('Drop PDFs here to add pages. Upload other documents from the library.');
            }}
          >
            {book && count > 0 ? (
              <ContinuousPages
                ref={navigation}
                stage={stage}
                doc={book}
                onReload={book.originalUnavailable ? reload : undefined}
                initialPage={page}
                zoom={zoom}
                restored={restored}
                onPosition={savePosition}
                onActive={setPage}
              />
            ) : (
              <div className='rd-message'>
                <output>
                  {(!book && error) ||
                    (!book
                      ? 'Opening document…'
                      : doc.kind === 'epub'
                        ? 'No synced PDF pages. The original EPUB is available in Export.'
                        : 'No pages listed in this document.')}
                </output>
                {!book && error && (
                  <Button variant='outline' onClick={reload}>
                    Try again
                  </Button>
                )}
              </div>
            )}
          </div>
        </section>
      </div>
      {book && error && (
        <div className='flex items-center justify-between gap-2 border-t bg-card px-3 py-1 text-xs'>
          <output>{error}</output>
          <Button type='button' size='sm' variant='ghost' onClick={() => setError('')}>
            Dismiss
          </Button>
        </div>
      )}
    </section>
  );
}
export function DocumentViewer({ documentID, ...props }: ViewerProps) {
  const doc = props.library.docs.get(documentID);
  if (!doc || doc.kind === 'folder') return null;
  return <Reader key={doc.version + '/' + documentID + '/' + (props.sheet ?? '')} {...props} doc={doc} />;
}
