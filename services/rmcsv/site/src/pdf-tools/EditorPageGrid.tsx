import { useLayoutEffect, useRef, useState, type KeyboardEvent } from 'react';
import { GripVertical, Check } from 'lucide-react';

import { pageGridInset, pageRowHeight as rowHeight, usePageDrag } from './usePageDrag';
import { type Page, type Crop, type Selection, type Source, arrange, pageLabel } from './editorModel';
import { PagePreview } from './PagePreview';
import type { LocalPreviews } from './LocalPDFPreview';

type Props = {
  pages: Page[];
  sources: Map<string, Source>;
  picked: Set<number>;
  busy: boolean;
  draftCrop?: Crop;
  previewQueue: LocalPreviews;
  revealRequest: { key: number };
  reveal: (key: number) => void;
  choose: (page: Page, extend: boolean) => void;
  onReorder: (pages: Page[], selection: Selection) => void;
};
export function EditorPageGrid({
  pages,
  sources,
  picked,
  busy,
  draftCrop,
  previewQueue,
  revealRequest,
  reveal,
  choose,
  onReorder,
}: Props) {
  const scroller = useRef<HTMLDivElement>(null);
  const [viewport, setViewport] = useState({ width: 0, height: 0, top: 0 });
  const cols = Math.max(1, Math.floor((viewport.width - 2 * pageGridInset) / 148));
  const firstRow = Math.max(0, Math.floor(viewport.top / rowHeight) - 1);
  const endRow = Math.ceil((viewport.top + viewport.height) / rowHeight) + 1;
  const firstIndex = Math.min(firstRow, Math.max(0, Math.ceil(pages.length / cols) - 1)) * cols;
  const slice =
    viewport.width && viewport.height
      ? pages.slice(firstIndex, Math.max(firstIndex + cols, endRow * cols))
      : [];
  const revealed = useRef<typeof revealRequest | null>(null);
  const [focusedKey, setFocusedKey] = useState(revealRequest.key);
  const pendingFocus = useRef(0);
  const focusKey = slice.some((p) => p.key === focusedKey)
    ? focusedKey
    : pages[Math.min(pages.length - 1, Math.floor(viewport.top / rowHeight) * cols)]?.key;

  useLayoutEffect(() => {
    const el = scroller.current!;
    const measure = () =>
      setViewport((v) =>
        v.width === el.clientWidth && v.height === el.clientHeight && v.top === el.scrollTop
          ? v
          : { width: el.clientWidth, height: el.clientHeight, top: el.scrollTop },
      );
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    const scroll = measure;
    el.addEventListener('scroll', scroll, { passive: true });
    measure();
    return () => {
      observer.disconnect();
      el.removeEventListener('scroll', scroll);
    };
  }, []);
  useLayoutEffect(() => {
    if (revealed.current === revealRequest || !viewport.width || !viewport.height) return;
    revealed.current = revealRequest;
    const n = pages.findIndex((p) => p.key === revealRequest.key);
    if (n !== -1) {
      const top = Math.floor(n / cols) * rowHeight;
      const el = scroller.current!;
      if (top < el.scrollTop) el.scrollTop = top;
      else if (top + rowHeight > el.scrollTop + el.clientHeight)
        el.scrollTop = Math.max(0, top + rowHeight - el.clientHeight);
    }
  }, [cols, pages, revealRequest, viewport.width, viewport.height]);
  useLayoutEffect(() => {
    if (!pendingFocus.current) return;
    const button = scroller.current?.querySelector<HTMLButtonElement>(
      '[data-output-key="' + pendingFocus.current + '"]',
    );
    if (button) {
      pendingFocus.current = 0;
      button.focus({ preventScroll: true });
    }
  });
  const marker = useRef<HTMLDivElement>(null);
  const moving = usePageDrag({
    marker,
    scroller,
    pages,
    selected: picked,
    columns: cols,
    busy,
    onDrop(key, keys, boundary) {
      let position = 0;
      for (let i = 0; i < boundary; i++) if (!keys.has(pages[i].key)) position++;
      const next = arrange(pages, keys, position);
      if (next.every((page, i) => page === pages[i])) return;
      onReorder(next, { keys, anchor: key });
      pendingFocus.current = key;
      setFocusedKey(key);
      reveal(key);
    },
  });
  function navigateCards(e: KeyboardEvent<HTMLButtonElement>, index: number) {
    if (e.altKey || e.ctrlKey || e.metaKey) return;
    const jump = cols * Math.max(1, Math.floor(viewport.height / rowHeight));
    const steps: Record<string, number> = {
      ArrowLeft: index - 1,
      ArrowRight: index + 1,
      ArrowUp: index - cols,
      ArrowDown: index + cols,
      PageUp: index - jump,
      PageDown: index + jump,
      Home: 0,
      End: pages.length - 1,
    };
    if (e.key === ' ' && e.shiftKey) {
      e.preventDefault();
      choose(pages[index], true);
    } else if (Object.hasOwn(steps, e.key)) {
      e.preventDefault();
      const next = pages[Math.max(0, Math.min(pages.length - 1, steps[e.key]))];
      pendingFocus.current = next.key;
      setFocusedKey(next.key);
      reveal(next.key);
    }
  }
  return (
    <div
      ref={scroller}
      className='pdf-page-scroll'
      aria-label='Output pages'
      tabIndex={pages.length ? -1 : 0}
      data-reordering={moving ? '' : undefined}
    >
      {!pages.length && <p className='pdf-empty'>Add a PDF or collected pages.</p>}
      <div className='pdf-page-space' style={{ height: Math.ceil(pages.length / cols) * rowHeight }}>
        <div
          className='pdf-page-grid'
          style={{
            gridTemplateColumns: 'repeat(' + cols + ', minmax(0, 1fr))',
            gridAutoRows: rowHeight,
            paddingInline: pageGridInset,
            top: Math.floor(firstIndex / cols) * rowHeight,
          }}
        >
          {slice.map((page, index) => {
            const source = sources.get(page.source)!;
            const label = pageLabel(page, source);
            return (
              <button
                type='button'
                key={page.key}
                className='pdf-page'
                aria-pressed={picked.has(page.key)}
                data-output-key={page.key}
                tabIndex={page.key === focusKey ? 0 : -1}
                onFocus={() => setFocusedKey(page.key)}
                onKeyDown={(e) => navigateCards(e, firstIndex + index)}
                aria-label={'Output page ' + (firstIndex + index + 1) + ': ' + label}
                disabled={busy}
                data-moving={moving?.has(page.key) ? '' : undefined}
                onClick={(e) => choose(page, e.shiftKey)}
              >
                {pages.length > 1 && (
                  <span className='pdf-page-grip' title='Drag to reorder' aria-hidden='true'>
                    <GripVertical />
                  </span>
                )}
                <PagePreview
                  page={page}
                  source={source}
                  queue={previewQueue}
                  draft={picked.has(page.key) ? draftCrop : undefined}
                />
                <span className='pdf-page-caption'>
                  <b>{firstIndex + index + 1}</b>
                  <span className='pdf-source-name' title={label}>
                    {page.note ? label : source.name}
                  </span>
                  {!page.note && (
                    <span className='pdf-source-page'>
                      p. {page.page}
                      {page.split ? ' ' + page.split : ''}
                    </span>
                  )}
                  <span className='rd-picker-check' aria-hidden='true'>
                    {picked.has(page.key) && <Check />}
                  </span>
                </span>
              </button>
            );
          })}
        </div>
        <div
          ref={marker}
          className='pdf-drop-line'
          style={cols === 1 ? { height: 3, width: 'calc(100% - 16px)' } : { height: rowHeight - 8 }}
          hidden
          aria-hidden='true'
        />
      </div>
    </div>
  );
}
