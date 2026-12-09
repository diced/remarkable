import {
  useCallback,
  useLayoutEffect,
  useRef,
  useState,
  type CSSProperties,
  type KeyboardEvent,
} from 'react';
import type { RenderedDocument } from '../render/pages';
import { PageRenderQueue } from './pageRenderQueue';
import { PageThumbnail } from './PageCanvas';

export function PageRail({
  doc,
  current,
  choose,
}: {
  doc: RenderedDocument;
  current: number;
  choose: (page: number) => void;
}) {
  const [queue] = useState(() => new PageRenderQueue());
  const list = useRef<HTMLElement>(null);
  const track = useRef<HTMLDivElement>(null);
  const position = useRef({ step: 0, top: 0 });
  const focusAfterScroll = useRef(0);
  const [focused, setFocused] = useState(0);
  const [visible, setVisible] = useState({
    first: current,
    last: current,
    tabFirst: current,
    tabLast: current,
  });
  const count = doc.pages.length;

  const measure = useCallback(
    (reveal?: number, topRow?: number) => {
      const viewport = list.current;
      const content = track.current;
      if (!viewport || !content || !count) return;
      const step = content.getBoundingClientRect().height / count;
      if (!step) return;
      const previous = position.current;
      if (topRow !== undefined) viewport.scrollTop = topRow * step;
      else if (previous.step && previous.step !== step) {
        viewport.scrollTop = (previous.top / previous.step) * step;
      }
      if (reveal !== undefined) {
        const top = (reveal - 1) * step;
        if (top < viewport.scrollTop) viewport.scrollTop = top;
        else if (top + step > viewport.scrollTop + viewport.clientHeight) {
          viewport.scrollTop = top + step - viewport.clientHeight;
        }
      }
      const top = viewport.scrollTop,
        bottom = top + viewport.clientHeight;
      position.current = { step, top };
      const first = Math.max(1, Math.floor(top / step) + 1);
      const last = Math.min(count, Math.ceil(bottom / step));
      // scrollTop may round a fractional row boundary to a whole CSS pixel.
      const tabFirst = Math.min(last, Math.ceil((top - 1) / step) + 1);
      const tabLast = Math.min(count, Math.max(tabFirst, Math.floor((bottom + 1) / step)));
      const active = document.activeElement;
      if (reveal === undefined && active instanceof HTMLButtonElement && viewport.contains(active)) {
        const page = Number(active.dataset.page);
        if (page < first || page > last) {
          const next = page < first ? tabFirst : tabLast;
          focusAfterScroll.current = next;
          setFocused(next);
        }
      }
      setVisible((prev) =>
        prev.first === first && prev.last === last && prev.tabFirst === tabFirst && prev.tabLast === tabLast
          ? prev
          : { first, last, tabFirst, tabLast },
      );
    },
    [count],
  );

  useLayoutEffect(() => {
    const observer = new ResizeObserver(() => measure());
    if (list.current) observer.observe(list.current);
    if (track.current) observer.observe(track.current);
    return () => observer.disconnect();
  }, [measure]);
  useLayoutEffect(() => {
    measure(current);
  }, [current, measure]);
  useLayoutEffect(() => {
    if (focusAfterScroll.current) {
      const target = list.current?.querySelector<HTMLButtonElement>(
        '[data-page="' + focusAfterScroll.current + '"]',
      );
      if (target) {
        target.focus({ preventScroll: true });
        focusAfterScroll.current = 0;
      }
    }
  }, [doc, focused, visible]);

  const key = (event: KeyboardEvent<HTMLButtonElement>, number: number) => {
    if (event.altKey || event.ctrlKey || event.metaKey) return;
    let next: number;
    switch (event.key) {
      case 'ArrowDown':
        next = Math.min(number + 1, count);
        break;
      case 'ArrowUp':
        next = Math.max(number - 1, 1);
        break;
      case 'PageDown':
      case 'PageUp': {
        const rows = Math.max(1, Math.floor(list.current!.clientHeight / event.currentTarget.offsetHeight));
        next = Math.max(1, Math.min(count, number + (event.key === 'PageDown' ? rows : -rows)));
        break;
      }
      case 'Home':
        next = 1;
        break;
      case 'End':
        next = count;
        break;
      default:
        return;
    }
    event.preventDefault();
    event.stopPropagation();
    if (next === number) return;
    focusAfterScroll.current = next;
    measure(next);
    setFocused(next);
  };
  const first = Math.max(1, visible.first - 1);
  const last = Math.min(count, visible.last + 1);
  const tabStop = focused || Math.max(visible.tabFirst, Math.min(current, visible.tabLast));
  return (
    <aside
      ref={list}
      className='page-rail'
      tabIndex={-1}
      aria-label='Page thumbnails'
      onScroll={() => measure()}
    >
      <div
        onBlur={(e) => {
          if (!e.currentTarget.contains(e.relatedTarget)) setFocused(0);
        }}
        ref={track}
        className='page-rail-track'
        style={{ '--page-count': count } as CSSProperties}
      >
        {Array.from({ length: last - first + 1 }, (_, index) => {
          const number = first + index;
          return (
            <button
              key={number}
              type='button'
              className='page-rail-item'
              data-page={number}
              style={{ '--row': number - 1 } as CSSProperties}
              aria-label={'Go to page ' + number}
              aria-current={number === current ? 'page' : undefined}
              tabIndex={number === tabStop ? 0 : -1}
              onFocus={() => setFocused(number)}
              onKeyDown={(event) => key(event, number)}
              onClick={() => choose(number)}
            >
              <PageThumbnail book={doc} number={number} queue={queue} />
              <span>{number}</span>
            </button>
          );
        })}
      </div>
    </aside>
  );
}
