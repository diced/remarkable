import { useEffectEvent, useLayoutEffect, useRef, useState, type KeyboardEvent } from 'react';
import { flushSync } from 'react-dom';
import { Check } from 'lucide-react';
import { PageThumbnail } from '../viewer/PageCanvas';
import { PageRenderQueue } from '../viewer/pageRenderQueue';
import { useDisplayDensity } from '../viewer/useDisplayDensity';
import type { RenderedDocument } from '../render/pages';
import type { PageSelection } from './selection';
import { useDocumentVisible } from '../viewer/visibility';

interface Props {
  book: RenderedDocument;
  current: number;
  restore: () => PickerPosition | null;
  save: (position: PickerPosition) => void;
  selected: PageSelection | null;
  onSelect: (page: number, anchor: number) => void;
}
export interface PickerPosition {
  columns: number;
  rowHeight: number;
  top: number;
  active: number;
  anchor: number;
  focused?: boolean;
}
const tileGap = 12,
  tileAspect = 3 / 4;
export default function ExportPicker({ book, current, restore, save, selected, onSelect }: Props) {
  const count = book.pages.length;
  const [queue] = useState(() => new PageRenderQueue());
  const activeTab = useDocumentVisible();
  const pixelRatio = useDisplayDensity();
  const scroller = useRef<HTMLElement>(null);
  const [view, setView] = useState({ width: 0, height: 0 });
  const [rows, setRows] = useState<{ first: number; end: number } | null>(null);
  const [restored] = useState(restore);
  const previousPosition = useRef(restored ? { ...restored } : null);
  const position = useRef<PickerPosition | null>(null);
  const [active, setActive] = useState(restored?.active ?? current);
  const anchor = useRef(restored?.anchor ?? current);
  const pendingFocus = useRef<'reveal' | 'retain' | null>(null);
  const previousGrid = useRef<{ columns: number; rowHeight: number } | null>(null);
  const scrollOffset = useRef(restored?.top ?? 0);
  const capacity = Math.max(1, Math.floor(view.width / 224));
  const columns = Math.min(count, capacity);
  const columnWidth = (view.width - tileGap) / columns - tileGap;
  const maxWidth = columns === 1 || count <= 3 ? 450 : 312;
  const availableHeight = Math.max(300, view.height - 2 * tileGap);
  const tileWidth = Math.max(1, Math.min(columnWidth, maxWidth, availableHeight * tileAspect));
  const tileHeight = tileWidth / tileAspect;
  const rowHeight = tileHeight + tileGap;
  const detailWidth = Math.ceil((tileWidth * pixelRatio) / 64) * 64;
  const rowCount = Math.ceil(count / columns);

  function trackScroll(top: number) {
    scrollOffset.current = top;
    const first = Math.floor(top / rowHeight);
    position.current = {
      columns,
      rowHeight,
      top,
      active,
      anchor: anchor.current,
    };
    const end = Math.ceil((top + view.height - tileGap) / rowHeight);
    setRows((prev) => (prev?.first === first && prev.end === end ? prev : { first, end }));
  }

  useLayoutEffect(() => {
    const el = scroller.current!;
    function measure() {
      const width = el.clientWidth,
        height = el.clientHeight;
      setView((prev) => (prev.width === width && prev.height === height ? prev : { width, height }));
    }
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    measure();
    return () => {
      observer.disconnect();
      if (position.current) save({ ...position.current, focused: el.contains(document.activeElement) });
    };
  }, [save]);

  useLayoutEffect(() => {
    if (rows && previousPosition.current?.focused) {
      previousPosition.current.focused = false;
      scroller.current?.querySelector<HTMLElement>('button[tabindex="0"]')?.focus({ preventScroll: true });
    }
  }, [rows]);

  useLayoutEffect(() => {
    const el = scroller.current!;
    if (!view.width || !view.height) return;
    const previous = previousGrid.current ?? restored;
    const reflow = previous && (previous.columns !== columns || previous.rowHeight !== rowHeight);
    const focused = el.contains(document.activeElement);
    if (reflow && !focused) {
      // Keep the same page near the top when rotating the phone or resizing the window.
      const oldRow = scrollOffset.current / previous.rowHeight;
      const firstPageIndex = Math.floor(oldRow) * previous.columns;
      el.scrollTop = (Math.floor(firstPageIndex / columns) + (oldRow % 1)) * rowHeight;
    } else if (!previousGrid.current) {
      el.scrollTop = scrollOffset.current;
    }
    if (
      !previous ||
      pendingFocus.current === 'reveal' ||
      (reflow && focused) ||
      (!previousGrid.current && previousPosition.current?.focused)
    ) {
      const top = Math.floor((active - 1) / columns) * rowHeight;
      if (top < el.scrollTop) el.scrollTop = top;
      else if (top + rowHeight > el.scrollTop + view.height)
        el.scrollTop = top - Math.max(0, view.height - rowHeight);
    }
    previousGrid.current = { columns, rowHeight };
    trackScroll(el.scrollTop);
    if (pendingFocus.current) {
      el.querySelector<HTMLElement>('[data-export-page="' + active + '"]')?.focus({ preventScroll: true });
      pendingFocus.current = null;
    }
  }, [active, columns, rowHeight, view.width, view.height]);

  function choose(page: number, extend: boolean) {
    setActive(page);
    onSelect(page, extend ? anchor.current : page);
    if (!extend) {
      anchor.current = page;
      if (position.current) position.current.anchor = page;
    }
  }
  function move(e: KeyboardEvent<HTMLButtonElement>, page: number) {
    if (e.altKey || e.ctrlKey || e.metaKey) return;
    const jump = columns * Math.max(1, Math.floor(view.height / rowHeight));
    let next: number;
    switch (e.key) {
      case 'ArrowLeft':
        next = page - 1;
        break;
      case 'ArrowRight':
        next = page + 1;
        break;
      case 'ArrowUp':
        next = page - columns;
        break;
      case 'ArrowDown':
        next = page + columns;
        break;
      case 'Home':
        next = 1;
        break;
      case 'End':
        next = count;
        break;
      case 'PageUp':
        next = page - jump;
        break;
      case 'PageDown':
        next = page + jump;
        break;
      case ' ':
      case 'Enter':
        if (e.shiftKey) {
          e.preventDefault();
          choose(page, true);
        }
        return;
      default:
        return;
    }
    e.preventDefault();
    next = Math.max(1, Math.min(count, next));
    if (next !== page) {
      pendingFocus.current = 'reveal';
      setActive(next);
    }
  }
  function scrolled(el: HTMLElement) {
    const top = el.scrollTop;
    trackScroll(top);
    const row = Math.floor((active - 1) / columns);
    const cardTop = row * rowHeight + tileGap;
    if (cardTop + tileHeight > top && cardTop < top + el.clientHeight) return;

    // Re-enter the grid where the user has scrolled. Keep keyboard focus inside it
    // when virtualization removes the formerly focused card.
    const firstFull = Math.ceil((top - tileGap) / rowHeight);
    const lastFull = Math.floor((top + el.clientHeight - tileHeight - tileGap) / rowHeight);
    const nextRow =
      firstFull <= lastFull
        ? Math.max(firstFull, Math.min(row, lastFull))
        : Math.floor((top + el.clientHeight / 2) / rowHeight);
    const target = Math.min(count, Math.max(0, nextRow) * columns + ((active - 1) % columns) + 1);
    if (el.contains(document.activeElement)) pendingFocus.current = 'retain';
    setActive(target);
  }
  const beforeTab = useEffectEvent((event: globalThis.KeyboardEvent) => {
    const el = scroller.current;
    if (event.key !== 'Tab' || !el || el.contains(event.target as Node)) return;
    const button = el.querySelector<HTMLButtonElement>('button[tabindex="0"]');
    const top = el.scrollTop;
    if (button && button.offsetTop < top + el.clientHeight && button.offsetTop + button.offsetHeight > top)
      return;
    // WebKit can move the viewport before delivering scroll. Mount its visible tab
    // stop before the native Tab action scrolls back to the previous one.
    flushSync(() => scrolled(el));
  });
  useLayoutEffect(() => {
    const panel = scroller.current?.closest('main');
    panel?.addEventListener('keydown', beforeTab, true);
    return () => panel?.removeEventListener('keydown', beforeTab, true);
  }, []);
  const visible: number[] = [];
  if (rows) {
    const first = Math.max(0, rows.first - 1) * columns + 1;
    const last = Math.min(count, (rows.end + 1) * columns);
    for (let n = first; n <= last; n++) visible.push(n);
    if (active < first) visible.unshift(active);
    else if (active > last) visible.push(active);
  }
  return (
    <section
      ref={scroller}
      className='rd-picker-scroll'
      tabIndex={-1}
      aria-label='Export page thumbnails'
      onScroll={(event) => scrolled(event.currentTarget)}
    >
      <div
        className='rd-picker-sheet'
        style={{
          height: view.width ? tileGap + rowCount * rowHeight : 0,
          width: tileGap + columns * (tileWidth + tileGap),
          marginInline: 'auto',
        }}
      >
        {visible.map((n) => (
          <button
            type='button'
            key={n}
            data-export-page={n}
            className='rd-picker-tile'
            aria-label={'Page ' + n}
            aria-pressed={selected?.has(n) ?? false}
            tabIndex={n === active ? 0 : -1}
            style={{
              width: tileWidth,
              height: tileHeight,
              left: tileGap + ((n - 1) % columns) * (tileWidth + tileGap),
              top: tileGap + Math.floor((n - 1) / columns) * rowHeight,
            }}
            onFocus={() => setActive(n)}
            onKeyDown={(e) => move(e, n)}
            onClick={(e) => choose(n, e.shiftKey)}
          >
            {activeTab ? (
              <PageThumbnail
                book={book}
                number={n}
                queue={queue}
                detailWidth={detailWidth}
                priority={rows && (n <= rows.first * columns || n > rows.end * columns) ? 1 : 0}
              />
            ) : (
              <span className='rd-thumb-image' aria-hidden='true' />
            )}
            <span className='rd-picker-caption'>
              <span>Page {n}</span>
              <span className='rd-picker-check' aria-hidden='true'>
                {selected?.has(n) && <Check />}
              </span>
            </span>
          </button>
        ))}
      </div>
    </section>
  );
}
