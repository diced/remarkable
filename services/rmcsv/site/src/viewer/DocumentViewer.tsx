import {
  useCallback,
  useEffect,
  useRef,
  useState,
  type ComponentPropsWithoutRef,
  type KeyboardEvent,
  type ReactNode,
} from 'react';
import { ArrowLeft, ChevronLeft, ChevronRight, PanelLeft, Maximize2 } from 'lucide-react';

import { Button } from '@/components/ui/button';

import type { Download, Library, LibraryDocument } from '../library/types';
import type { Page } from '../render/pages';

import { useReaderDocument } from './useReaderDocument';
import ContinuousPages, { type PageNavigation } from './ContinuousPages';
import { PageRail } from './PageRail';
import type { Zoom } from './pageLayout';
import { preference, save } from './preferences';

const scales = [0.5, 0.75, 1, 1.25, 1.5, 2, 3];
interface ViewerProps {
  library: Library;
  documentID: string;
  back: () => void;
  download: Download;
  onExport?: (page: number) => void;
  onTools?: (page: number, files: File[]) => void;
  renderCollection?: (pages: readonly Page[], index: number) => ReactNode;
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
  back,
  download,
  onExport,
  onTools,
  renderCollection,
}: Omit<ViewerProps, 'documentID'> & { doc: LibraryDocument }) {
  const root = useRef<HTMLElement>(null),
    stage = useRef<HTMLElement>(null),
    navigation = useRef<PageNavigation>(null);
  const { book, page, setPage, restored, savePosition, error, setError, reload } = useReaderDocument(
    library,
    doc,
  );
  const [draft, setDraft] = useState<string | null>(null);
  const [rail, showRail] = useState(() => preference('thumbnails') === 'true');
  const [zoom, setZoom] = useState<Zoom>(() => {
    const z = preference('zoom');
    return z === 'width' || z === 'fit' ? z : scales.includes(Number(z)) ? Number(z) : 'fit';
  });
  const [full, setFull] = useState(false);
  const count = book?.pages.length ?? 0;
  const go = (n: number) => {
    if (count && Number.isFinite(n)) {
      setDraft(null);
      navigation.current?.jump(Math.max(1, Math.min(count, Math.floor(n))));
    }
  };
  const active = useCallback(
    (n: number) => {
      setPage(n);
      setDraft(null);
    },
    [setPage],
  );
  useEffect(() => {
    document.title = doc.title;
    stage.current?.focus({ preventScroll: true });
  }, [doc.title]);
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
        e.target.closest('input,select,textarea,[contenteditable=true],dialog[open]'))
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
  function submitPage() {
    if (draft !== null && /^\d+$/.test(draft) && Number(draft) > 0) go(Number(draft));
    else setDraft(null);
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
                <form
                  className='rd-pager'
                  onSubmit={(e) => {
                    e.preventDefault();
                    submitPage();
                    stage.current?.focus({ preventScroll: true });
                  }}
                >
                  <input
                    aria-label='Page number'
                    type='text'
                    inputMode='numeric'
                    autoComplete='off'
                    value={draft ?? page}
                    onFocus={(e) => e.target.select()}
                    onChange={(e) => setDraft(e.target.value.replace(/\D/g, ''))}
                    onBlur={submitPage}
                    onKeyDown={(e) => {
                      if (e.key === 'Escape') setDraft(null);
                    }}
                  />
                  <span>of {count}</span>
                </form>
                <ReaderIconButton label='Next page' disabled={page === count} onClick={() => go(page + 1)}>
                  <ChevronRight />
                </ReaderIconButton>
              </div>
            )}
            <div className='rd-control-group'>
              {renderCollection?.(book.pages, page - 1)}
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
          {onExport ? (
            <Button variant='outline' onClick={() => onExport(page)}>
              Export
            </Button>
          ) : (
            <Button variant='outline' onClick={() => download(doc, false)}>
              Export .rmdoc
            </Button>
          )}
        </div>
      </header>
      <div className='rd-body'>
        {book && count > 1 && rail && <PageRail doc={book} current={page} choose={go} />}
        <section className='rd-stage' ref={stage} aria-label='Document pages' tabIndex={-1}>
          <div
            className='rd-drop-area'
            onDragOver={(e) => {
              if (onTools && e.dataTransfer.types.includes('Files')) e.preventDefault();
            }}
            onDrop={(e) => {
              const files = Array.from(e.dataTransfer.files);
              if (
                onTools &&
                files.length &&
                files.every((f) => f.type === 'application/pdf' || /\.pdf$/i.test(f.name))
              ) {
                e.preventDefault();
                e.stopPropagation();
                onTools(page, files);
              }
            }}
          >
            {book && count > 0 ? (
              <ContinuousPages
                ref={navigation}
                stage={stage}
                doc={book}
                initialPage={page}
                zoom={zoom}
                restored={restored}
                onPosition={savePosition}
                onActive={active}
              />
            ) : (
              <div className='rd-message'>
                <output>
                  {error ||
                    (!book
                      ? 'Opening document…'
                      : doc.kind === 'epub'
                        ? 'No synced PDF pages. The original EPUB is available in Export.'
                        : 'No pages listed in this document.')}
                </output>
                {error && (
                  <Button variant='outline' onClick={reload}>
                    Try again
                  </Button>
                )}
              </div>
            )}
          </div>
        </section>
      </div>
      {book && error && <output className='rd-error'>{error}</output>}
    </section>
  );
}
export function DocumentViewer({ documentID, ...props }: ViewerProps) {
  const doc = props.library.docs.get(documentID);
  if (!doc || doc.kind === 'folder') return null;
  return <Reader key={props.library.head.signature + '/' + documentID} {...props} doc={doc} />;
}
