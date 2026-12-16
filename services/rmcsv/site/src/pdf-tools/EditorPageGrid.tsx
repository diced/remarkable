import { useLayoutEffect, useRef, useState, type KeyboardEvent } from 'react';
import { GripVertical, Check } from 'lucide-react';

import { moveInGrid, revealThumbnail } from '../lib/grid';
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
  anchorIndex: number;
  onSelect: (selection: Selection) => void;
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
  anchorIndex,
  onSelect,
  onReorder,
}: Props) {
  const scroller = useRef<HTMLDivElement>(null);
  const [viewport, setViewport] = useState({ cols: 1, height: 0, first: 0, end: 0 });
  const { cols, first, end } = viewport;
  const firstIndex = Math.max(0, first - 1) * cols;
  const slice = end ? pages.slice(firstIndex, (end + 1) * cols) : [];
  const revealed = useRef<typeof revealRequest | null>(null);
  const [focusedKey, setFocusedKey] = useState(revealRequest.key);
  const pendingFocus = useRef(0);
  const retainFocus = useRef(false);
  const focusKey = slice.some(
    (p, i) => p.key === focusedKey && firstIndex + i >= first * cols && firstIndex + i < end * cols,
  )
    ? focusedKey
    : pages[Math.min(first * cols, pages.length - 1)]?.key;

  useLayoutEffect(() => {
    const el = scroller.current!;
    const measure = () => {
      const cols = Math.max(1, Math.floor((el.clientWidth - 2 * pageGridInset) / 148));
      const height = el.clientHeight;
      const top = Math.max(0, el.scrollTop);
      const first = Math.floor(top / rowHeight);
      const end = height ? Math.ceil((top + height) / rowHeight) : 0;
      // Scrolling within a row only moves the browser's viewport.
      retainFocus.current = el.contains(document.activeElement);
      setViewport((v) =>
        v.cols === cols && v.height === height && v.first === first && v.end === end
          ? v
          : { cols, height, first, end },
      );
    };
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    el.addEventListener('scroll', measure, { passive: true });
    measure();
    return () => {
      observer.disconnect();
      el.removeEventListener('scroll', measure);
    };
  }, []);
  useLayoutEffect(() => {
    if (revealed.current === revealRequest || !viewport.height) return;
    revealed.current = revealRequest;
    const n = pages.findIndex((p) => p.key === revealRequest.key);
    if (n !== -1) revealThumbnail(scroller.current!, n + 1, cols, rowHeight);
  }, [cols, pages, revealRequest, viewport.height]);
  useLayoutEffect(() => {
    const target = pendingFocus.current || (retainFocus.current ? focusKey : 0);
    retainFocus.current = false;
    if (!target || busy) return;
    const button = scroller.current?.querySelector<HTMLButtonElement>('[data-output-key="' + target + '"]');
    if (button) {
      pendingFocus.current = 0;
      if (button !== document.activeElement) button.focus({ preventScroll: true });
    }
  }, [viewport, focusKey, busy, revealRequest]);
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
  // Restore the original picks when a Shift range shrinks or changes direction.
  const extension = useRef<{ base: Set<number>; start: number; add: boolean; result: Set<number> } | null>(
    null,
  );
  function choose(index: number, extend: boolean, from = anchorIndex) {
    const anchor = pages[index].key;
    const { start, base, add } =
      extend && extension.current?.result === picked
        ? extension.current
        : { start: extend && from >= 0 ? from : index, base: picked, add: !picked.has(anchor) };
    const keys = new Set(base);
    for (let i = Math.min(start, index); i <= Math.max(start, index); i++) {
      if (add) keys.add(pages[i].key);
      else keys.delete(pages[i].key);
    }
    extension.current = extend ? { start, base, add, result: keys } : null;
    onSelect({ keys, anchor });
  }
  function navigateCards(e: KeyboardEvent<HTMLButtonElement>, index: number) {
    if (e.altKey || e.ctrlKey || e.metaKey) return;
    if ((e.key === ' ' || e.key === 'Enter') && e.shiftKey) {
      e.preventDefault();
      choose(index, true);
      return;
    }
    const n = moveInGrid(e.key, index + 1, pages.length, cols, viewport.height / rowHeight);
    if (n === undefined) return;
    e.preventDefault();
    if (n === index + 1) return;
    if (e.shiftKey) choose(n - 1, true, index);
    else extension.current = null;
    const next = pages[n - 1];
    pendingFocus.current = next.key;
    setFocusedKey(next.key);
    reveal(next.key);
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
                onClick={(e) => choose(firstIndex + index, e.shiftKey)}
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
