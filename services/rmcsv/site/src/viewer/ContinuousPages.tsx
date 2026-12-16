import {
  useCallback,
  useImperativeHandle,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type Ref,
  type RefObject,
} from 'react';
import type { RenderedDocument } from '../render/pages';
import type { Zoom } from './pageLayout';
import {
  clamp,
  PageLayout,
  PageScale,
  PageSizes,
  type ReaderViewport,
  type ReadingAnchor,
  type Size,
} from './pageLayout';
import { PageRenderQueue } from './pageRenderQueue';
import { PageCanvas } from './PageCanvas';
import { useDisplayDensity } from './useDisplayDensity';

export interface PageNavigation {
  jump: (page: number) => void;
  zoomLevel: () => number | undefined;
}
interface Props {
  ref: Ref<PageNavigation>;
  stage: RefObject<HTMLElement | null>;
  doc: RenderedDocument;
  initialPage: number;
  zoom: Zoom;
  onActive: (page: number) => void;
  onReload?: () => void;
  restored?: ReadingAnchor;
  onPosition: (anchor: ReadingAnchor) => void;
}

type Position = { layout: PageLayout; top: number; physical: number; left: number };

function logicalScroll(before: Position, physical: number, nativeGesture: boolean) {
  const { layout, top } = before;
  if (layout.height === layout.trackHeight) return physical;
  const delta = physical - before.physical;
  const height = layout.view.height;
  if (
    physical <= 0 ||
    physical >= layout.trackHeight - height - 1 ||
    (!nativeGesture && Math.abs(delta) > height * 2)
  ) {
    return layout.toLogical(physical);
  }
  return clamp(top + delta, 0, layout.height - height);
}

function atPreviousOffset(actual: number, previous: number, limit: number) {
  // CSSOM reports integer scroll extents, but Firefox clamps to a fractional end.
  return actual === clamp(previous, 0, limit) || (previous > actual && Math.abs(actual - limit) < 1);
}

function livePosition(before: Position, el: HTMLElement | null, nativeGesture: boolean): Position {
  if (!el) return before;
  const physical = el.scrollTop,
    left = el.scrollLeft;
  // A layout change can clamp the DOM offsets to a smaller track. Only an
  // additional difference represents a scroll the browser hasn't dispatched yet.
  if (
    atPreviousOffset(physical, before.physical, el.scrollHeight - el.clientHeight) &&
    atPreviousOffset(left, before.left, el.scrollWidth - el.clientWidth)
  )
    return before;
  return { layout: before.layout, top: logicalScroll(before, physical, nativeGesture), physical, left };
}

export default function ContinuousPages({
  ref,
  stage,
  doc,
  initialPage,
  zoom,
  onActive,
  onReload,
  restored,
  onPosition,
}: Props) {
  const [view, setView] = useState<ReaderViewport | null>(null);
  const [sizes, setSizes] = useState(() => new PageSizes());
  const [range, setRange] = useState({ first: 1, last: 0, center: initialPage, origin: 0, backwards: false });
  const [queue] = useState(() => new PageRenderQueue());
  const pixelRatio = Math.min(useDisplayDensity(), 2);
  const position = useRef<Position | null>(null);
  const lastPage = useRef(initialPage);
  const jump = useRef<{ page: number; anchor?: ReadingAnchor } | null>({
    page: initialPage,
    anchor: restored,
  });
  const saveTimer = useRef<number | undefined>(undefined);
  const lastZoom = useRef(zoom);
  const nativeGesture = useRef(false);
  const track = useRef<HTMLDivElement>(null);
  // When Suspense reveals this reader, child layout effects can run before the
  // ancestor's ref is reattached. The track already belongs to the live viewport.
  const viewport = useCallback(
    () => track.current?.closest<HTMLElement>('.rd-stage') ?? stage.current,
    [stage],
  );

  const saveLocation = useCallback(
    (el = viewport()) => {
      window.clearTimeout(saveTimer.current);
      saveTimer.current = undefined;
      const old = position.current;
      if (!old) return;
      const live = livePosition(old, el, nativeGesture.current);
      // The first placeholder may be too small to represent a restored pan.
      const pending = live === old ? jump.current?.anchor : undefined;
      onPosition(pending ?? live.layout.anchor(live.top, live.left));
    },
    [viewport, onPosition],
  );
  useLayoutEffect(() => {
    const el = viewport();
    const hide = () => saveLocation();
    const visibility = () => {
      if (document.hidden) hide();
    };
    window.addEventListener('pagehide', hide);
    document.addEventListener('visibilitychange', visibility);
    return () => {
      window.removeEventListener('pagehide', hide);
      document.removeEventListener('visibilitychange', visibility);
      saveLocation(el?.isConnected ? el : null);
    };
  }, [saveLocation, viewport]);

  useLayoutEffect(() => {
    const el = viewport();
    if (!el) return;
    const measure = () => {
      const width = el.clientWidth,
        height = el.clientHeight;
      if (!width || !height) return;
      const gutter = parseFloat(getComputedStyle(el).getPropertyValue('--rd-page-gutter')) || 8;
      setView((old) =>
        old?.width === width && old.height === height && old.gutter === gutter
          ? old
          : { width, height, gutter },
      );
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    return () => observer.disconnect();
  }, [viewport]);

  const onMeasure = useCallback((number: number, size: Size) => {
    if (!(size.width > 0 && size.height > 0 && Number.isFinite(size.width) && Number.isFinite(size.height)))
      return;
    setSizes((known) => known.withPage(number, size));
  }, []);
  const scale = useMemo(() => (view ? new PageScale(view, zoom) : null), [view, zoom]);
  const layout = useMemo(
    () => (scale ? new PageLayout(doc.pages.length, scale, sizes, restored) : null),
    [scale, doc.pages.length, sizes, restored],
  );

  const publish = useCallback(
    (value: Position) => {
      const { layout, top, physical, left } = value;
      const active = layout.at(top + layout.view.height / 2);
      if (active !== lastPage.current || layout !== position.current?.layout) {
        const box = layout.bounds(active);
        const el = viewport();
        if (el && (left >= box.left + box.width || left + layout.view.width <= box.left)) {
          // A pan on a landscape sheet can place a narrower sheet entirely off-screen.
          el.scrollLeft = layout.offset(active).left;
          value.left = el.scrollLeft;
        }
      }
      const previous = position.current;
      position.current = value;
      if (active !== lastPage.current) {
        lastPage.current = active;
        onActive(active);
      }
      let first = layout.at(top),
        last = layout.at(top + layout.view.height);
      const firstBox = layout.bounds(first);
      if (first < last && firstBox.top + firstBox.height <= top) first++;
      if (last > first && layout.bounds(last).top >= top + layout.view.height) last--;
      const center = clamp(active, first, last);
      const origin = top - physical;
      setRange((old) => {
        const backwards =
          previous?.layout === layout && top !== previous.top ? top < previous.top : old.backwards;
        return old.first === first &&
          old.last === last &&
          old.center === center &&
          old.origin === origin &&
          old.backwards === backwards
          ? old
          : { first, last, center, origin, backwards };
      });
      if (saveTimer.current === undefined) saveTimer.current = window.setTimeout(saveLocation, 200);
    },
    [viewport, onActive, saveLocation],
  );

  const place = useCallback(
    (model: PageLayout, page: number, anchor?: ReadingAnchor) => {
      const el = viewport();
      if (!el) return;
      const { top, left } = model.offset(page, anchor);
      const physical = model.toPhysical(top);
      if (Math.abs(el.scrollTop - physical) > 0.5 || Math.abs(el.scrollLeft - left) > 0.5) {
        el.scrollTo(left, physical);
      }
      publish({
        layout: model,
        top: model.height === model.trackHeight ? el.scrollTop : top,
        physical: el.scrollTop,
        left: el.scrollLeft,
      });
    },
    [viewport, publish],
  );

  useImperativeHandle(
    ref,
    () => ({
      jump(page) {
        jump.current = { page };
        if (layout) place(layout, page);
      },
      zoomLevel: () => scale?.zoomLevel(sizes.at(lastPage.current)),
    }),
    [layout, place, scale, sizes],
  );

  // Pin the same point on the sheet as neighboring sheets acquire their real dimensions.
  useLayoutEffect(() => {
    if (!layout) return;
    const prior = position.current;
    const before = prior && livePosition(prior, viewport(), nativeGesture.current);
    if (lastZoom.current !== zoom || before !== prior) jump.current = null;
    lastZoom.current = zoom;
    const pinned = jump.current;
    if (pinned) place(layout, pinned.page, pinned.anchor);
    else if (before) {
      const anchor = before.layout.anchor(before.top, before.left);
      place(layout, anchor.page, anchor);
    }
  }, [layout, zoom, place, viewport]);

  useLayoutEffect(() => {
    const el = viewport();
    if (!el) return;
    const onGesture = () => {
      nativeGesture.current = true;
    };
    const onGestureEnd = () => {
      nativeGesture.current = false;
    };
    function onScroll() {
      const prior = position.current;
      if (!el || !prior) return;
      const physical = el.scrollTop;
      if (physical === prior.physical && el.scrollLeft === prior.left) return;
      jump.current = null;
      const model = prior.layout,
        viewHeight = model.view.height;
      const top = logicalScroll(prior, physical, nativeGesture.current);
      if (model.height > model.trackHeight) {
        const limit = model.trackHeight - viewHeight;
        const mapped = model.toPhysical(top);
        if (Math.abs(physical - mapped) > Math.min(2000, limit / 8)) el.scrollTop = mapped;
      }
      publish({ layout: model, top, physical: el.scrollTop, left: el.scrollLeft });
    }
    el.addEventListener('wheel', onGesture, { passive: true });
    el.addEventListener('touchmove', onGesture, { passive: true });
    el.addEventListener('pointerdown', onGestureEnd);
    el.addEventListener('scrollend', onGestureEnd);
    el.addEventListener('scroll', onScroll, { passive: true });
    return () => {
      el.removeEventListener('wheel', onGesture);
      el.removeEventListener('touchmove', onGesture);
      el.removeEventListener('pointerdown', onGestureEnd);
      el.removeEventListener('scrollend', onGestureEnd);
      el.removeEventListener('scroll', onScroll);
    };
  }, [viewport, publish]);

  if (!layout || !scale) return <div ref={track} className='rd-page-track' />;
  const sheets = [];
  const startPage = Math.max(1, range.first - (range.backwards ? 2 : 1));
  const endPage = range.last ? Math.min(doc.pages.length, range.last + (range.backwards ? 1 : 2)) : 0;
  for (let number = startPage; number <= endPage; number++) {
    const box = layout.bounds(number);
    const distance = Math.max(range.first - number, number - range.last, 0);
    const ahead = range.backwards ? number < range.first : number > range.last;
    // Visible sheets rank at or below zero, with the current page first.
    const priority =
      distance === 0 ? Math.abs(number - range.center) - (range.last - range.first) : ahead ? distance : 3;
    sheets.push(
      <article
        key={number}
        className='rd-sheet'
        data-page={number}
        aria-label={'Page ' + number}
        style={{ ...box, top: box.top - range.origin }}
      >
        <PageCanvas
          book={doc}
          number={number}
          width={box.width}
          ratio={pixelRatio}
          queue={queue}
          priority={priority}
          onMeasure={onMeasure}
          onReload={doc.pages[number - 1].sourcePage === null ? undefined : onReload}
        />
      </article>,
    );
  }
  return (
    <div ref={track} className='rd-page-track' style={{ height: layout.trackHeight, width: layout.width }}>
      {sheets}
    </div>
  );
}
