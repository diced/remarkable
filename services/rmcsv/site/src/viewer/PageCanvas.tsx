import { Button } from '@/components/ui/button';
import { useCallback, useEffect, useRef, useState } from 'react';
import type { RenderedDocument } from '../render/pages';
import type { DrawPage, PageRenderQueue } from './pageRenderQueue';
import { pendingPageFit, type PageScale, type Size } from './pageLayout';

// Scrolling changes a pending job's priority. It never invalidates a finished image.
function usePageRequest(queue: PageRenderQueue, priority: number) {
  const job = useRef<ReturnType<PageRenderQueue['request']> | null>(null);
  const rank = useRef(priority);
  useEffect(() => {
    rank.current = priority;
    job.current?.setPriority(priority);
  }, [priority]);

  return useCallback(
    (draw: DrawPage) => {
      const work = queue.request(rank.current, draw);
      job.current = work;
      return () => {
        job.current = null;
        work.cancel();
      };
    },
    [queue],
  );
}

export function PageCanvas({
  book,
  number,
  scale,
  ratio,
  queue,
  priority,
  onMeasure,
  onReload,
}: {
  book: RenderedDocument;
  number: number;
  scale: PageScale;
  ratio: number;
  queue: PageRenderQueue;
  priority: number;
  onMeasure: (n: number, size: Size) => void;
  onReload?: () => void;
}) {
  const target = useRef<HTMLDivElement>(null);
  const drawn = useRef<{ book: RenderedDocument; number: number; size: Size; pixels: number } | null>(null);
  const pending = useRef<{ resize: (next: PageScale) => boolean; cancel: () => void } | null>(null);
  const [status, setStatus] = useState<{ error?: string; notice?: string; preview?: boolean }>();
  const [attempt, setAttempt] = useState(0);
  function retry() {
    if (onReload) return onReload();
    drawn.current = null;
    setStatus(undefined);
    setAttempt((n) => n + 1);
  }
  const request = usePageRequest(queue, priority);
  // Viewport changes can keep an in-flight paint. Other changes and
  // unmounts always release the queued job, including its network reads.
  useEffect(
    () => () => {
      pending.current?.cancel();
      pending.current = null;
    },
    [book, number, ratio, request, onMeasure, attempt],
  );
  useEffect(() => {
    const el = target.current;
    if (!el || pending.current?.resize(scale)) return;
    pending.current?.cancel();
    pending.current = null;
    const oldPage = drawn.current;
    if (
      oldPage?.book === book &&
      oldPage.number === number &&
      oldPage.pixels === scale.size(oldPage.size).width * ratio
    )
      return;
    drawn.current = null;
    const { fitWidth, resize } = pendingPageFit(scale, ratio);
    const cancel = request(async (signal) => {
      try {
        const painted = await book.render(number - 1, scale.view.width * ratio, signal, { fitWidth });
        if (signal.aborted) {
          painted.canvas.width = 0;
          return;
        }
        const size = { width: painted.width, height: painted.height };
        drawn.current = { book, number, size, pixels: fitWidth(size) };
        onMeasure(number, size);
        const old = el.firstElementChild;
        el.replaceChildren(painted.canvas);
        if (old instanceof HTMLCanvasElement) old.width = 0;
        setStatus({ notice: painted.warnings.join(' '), preview: painted.preview });
      } catch (error) {
        if (!signal.aborted)
          setStatus({ error: error instanceof Error ? error.message : 'Could not draw this sheet.' });
      } finally {
        if (!signal.aborted) pending.current = null;
      }
    });
    pending.current = { cancel, resize };
  }, [book, number, scale, ratio, request, onMeasure, attempt]);
  useEffect(() => {
    const el = target.current;
    return () => {
      drawn.current = null;
      const old = el?.firstElementChild;
      if (old instanceof HTMLCanvasElement) old.width = 0;
    };
  }, []);
  return (
    <>
      <div ref={target} className='rd-paint' />
      {!status && <span className='rd-sheet-loading'>Opening page…</span>}
      {status?.error && (
        <div className='rd-page-error rd-message'>
          <output>{status.error}</output>
          <Button type='button' variant='outline' onClick={retry}>
            {onReload ? 'Retry PDF' : 'Retry page'}
          </Button>
        </div>
      )}
      {status?.notice && (
        <details className='rd-warning'>
          <summary>{status.preview ? 'Tablet preview' : 'Page rendering notice'}</summary>
          <p>{status.notice}</p>
          {status.preview && (
            <Button type='button' size='sm' variant='outline' onClick={retry}>
              {onReload ? 'Retry PDF' : 'Retry full page'}
            </Button>
          )}
        </details>
      )}
    </>
  );
}

export function PageThumbnail({
  book,
  number,
  queue,
  priority = 0,
  detailWidth,
}: {
  book: RenderedDocument;
  number: number;
  queue: PageRenderQueue;
  priority?: number;
  detailWidth?: number;
}) {
  const [src, setSrc] = useState<string | null>('');
  const request = usePageRequest(queue, priority);
  useEffect(() => {
    let url = '';
    const cancel = request(async (signal) => {
      try {
        const blob = await book.thumbnail(number - 1, signal, detailWidth);
        if (signal.aborted) return;
        url = URL.createObjectURL(blob);
        setSrc(url);
      } catch {
        if (!signal.aborted) setSrc(null);
      }
    });
    return () => {
      cancel();
      if (url) URL.revokeObjectURL(url);
    };
  }, [book, number, request, detailWidth]);
  return (
    <span className='rd-thumb-image'>{src === null ? 'No preview' : src && <img alt='' src={src} />}</span>
  );
}
