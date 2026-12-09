import { useLayoutEffect, useRef, useState, type RefObject } from 'react';

export const pageGridInset = 4;
export const pageRowHeight = 178;

type Options = {
  scroller: RefObject<HTMLDivElement | null>;
  marker: RefObject<HTMLDivElement | null>;
  pages: readonly { key: number }[];
  selected: Set<number>;
  columns: number;
  busy: boolean;
  onDrop: (key: number, keys: Set<number>, boundary: number) => void;
};

export function usePageDrag({ scroller, marker, pages, selected, columns, busy, onDrop }: Options) {
  const swallowClick = useRef(false);
  const [moving, setMoving] = useState<Set<number> | null>(null);
  const drop = useRef(onDrop);
  useLayoutEffect(() => {
    drop.current = onDrop;
  }, [onDrop]);

  useLayoutEffect(() => {
    const el = scroller.current;
    const line = marker.current;
    if (!el || !line || busy || pages.length < 2) return;
    const grid = el;
    const indicator = line;
    let cancelGesture: (() => void) | undefined;

    function start(e: PointerEvent) {
      if (!e.isPrimary || e.button !== 0 || !(e.target instanceof Element)) return;
      cancelGesture?.();
      swallowClick.current = false;
      const card = e.target.closest<HTMLButtonElement>('[data-output-key]');
      if (!card || card.disabled || (e.pointerType === 'touch' && !e.target.closest('.pdf-page-grip')))
        return;
      const key = Number(card.dataset.outputKey);
      const keys = selected.has(key) ? selected : new Set([key]);
      const pointer = e.pointerId;
      const threshold = e.pointerType === 'touch' ? 7 : 5;
      const startX = e.clientX,
        startY = e.clientY;
      const startScroll = grid.scrollTop;
      let x = startX,
        y = startY;
      let active = false,
        frame = 0,
        previousFrame = 0;
      let boundary: number | null = null;
      const listeners = new AbortController();
      const options = { signal: listeners.signal, capture: true };

      function paint() {
        const rect = grid.getBoundingClientRect();
        const localX = x - rect.left - grid.clientLeft,
          localY = y - rect.top - grid.clientTop;
        const width = grid.clientWidth,
          height = grid.clientHeight;
        const atOrigin = Math.hypot(x - startX, y - startY + grid.scrollTop - startScroll) < threshold;
        if (atOrigin || localX < 0 || localX >= width || localY < 0 || localY >= height) {
          boundary = null;
          indicator.hidden = true;
          return 0;
        }
        const gridY = localY + grid.scrollTop;
        if (columns === 1) {
          boundary = Math.min(pages.length, Math.round(gridY / pageRowHeight));
          const markerY = Math.max(
            0,
            Math.min(pages.length * pageRowHeight - 3, boundary * pageRowHeight - 1.5),
          );
          indicator.style.transform = 'translate(' + (pageGridInset + 4) + 'px, ' + markerY + 'px)';
        } else {
          const cellWidth = (width - 2 * pageGridInset) / columns;
          const row = Math.floor(gridY / pageRowHeight);
          const column = Math.max(0, Math.min(columns, Math.round((localX - pageGridInset) / cellWidth)));
          boundary = Math.min(pages.length, row * columns + column);
          const markerRow = Math.min(row, Math.floor((pages.length - 1) / columns));
          const markerX = pageGridInset + (boundary - markerRow * columns) * cellWidth;
          indicator.style.transform =
            'translate(' + (markerX - 1.5) + 'px, ' + (markerRow * pageRowHeight + 4) + 'px)';
        }
        indicator.hidden = false;

        const edge = Math.min(64, height / 4);
        if (localY < edge && grid.scrollTop > 0) return (localY - edge) / edge;
        if (localY > height - edge && grid.scrollTop + height < grid.scrollHeight - 1)
          return (localY - height + edge) / edge;
        return 0;
      }

      function scrollFrame(now: number) {
        frame = 0;
        const speed = paint();
        if (!speed) {
          previousFrame = 0;
          return;
        }
        const elapsed = previousFrame ? Math.min(now - previousFrame, 32) : 16;
        previousFrame = now;
        grid.scrollTop += Math.sign(speed) * Math.max(1, Math.abs(speed) * elapsed * 1.25);
        frame = requestAnimationFrame(scrollFrame);
      }

      function refresh() {
        if (active && paint() && !frame) frame = requestAnimationFrame(scrollFrame);
      }
      function end() {
        listeners.abort();
        cancelAnimationFrame(frame);
        cancelGesture = undefined;
        indicator.hidden = true;
        if (active) {
          setMoving(null);
          if (grid.hasPointerCapture(pointer)) grid.releasePointerCapture(pointer);
        }
      }
      function move(event: PointerEvent) {
        if (event.pointerId !== pointer) return;
        x = event.clientX;
        y = event.clientY;
        if (!active) {
          if (Math.hypot(x - startX, y - startY) < threshold) return;
          active = true;
          swallowClick.current = true;
          // The starting thumbnail can unmount during an edge scroll.
          grid.setPointerCapture(pointer);
          setMoving(keys);
        }
        event.preventDefault();
        refresh();
      }
      function finish(event: PointerEvent) {
        if (event.pointerId !== pointer) return;
        x = event.clientX;
        y = event.clientY;
        if (active) paint();
        end();
        if (active && boundary !== null) drop.current(key, keys, boundary);
      }
      function cancel(event: PointerEvent) {
        if (event.pointerId === pointer) end();
      }
      cancelGesture = end;
      window.addEventListener('pointermove', move, { ...options, passive: false });
      window.addEventListener('pointerup', finish, options);
      window.addEventListener('pointercancel', cancel, options);
      grid.addEventListener(
        'lostpointercapture',
        (event) => {
          if (event.target === grid) cancel(event);
        },
        options,
      );
      grid.addEventListener('scroll', refresh, { ...options, passive: true });
      window.addEventListener(
        'keydown',
        (event) => {
          if (event.key === 'Escape') {
            event.preventDefault();
            end();
          }
        },
        options,
      );
      window.addEventListener('blur', end, { signal: listeners.signal });
      document.addEventListener(
        'visibilitychange',
        () => {
          if (document.hidden) end();
        },
        options,
      );
    }

    function click(e: MouseEvent) {
      if (swallowClick.current && e.detail !== 0) {
        swallowClick.current = false;
        e.preventDefault();
        e.stopPropagation();
      }
    }
    grid.addEventListener('pointerdown', start);
    grid.addEventListener('click', click, true);
    return () => {
      cancelGesture?.();
      grid.removeEventListener('pointerdown', start);
      grid.removeEventListener('click', click, true);
    };
  }, [scroller, marker, pages, selected, columns, busy]);
  return moving;
}
