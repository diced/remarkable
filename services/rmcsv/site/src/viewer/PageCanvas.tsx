import { Button } from '@/components/ui/button';
import { useEffect, useRef, useState } from 'react';
import type { RenderedDocument } from '../render/pages';
import type { PageRenderQueue } from './pageRenderQueue';
import type { Size } from './pageLayout';

export function PageCanvas({
  book,
  number,
  width,
  ratio,
  queue,
  priority,
  onMeasure,
}: {
  book: RenderedDocument;
  number: number;
  width: number;
  ratio: number;
  queue: PageRenderQueue;
  priority: number;
  onMeasure: (n: number, size: Size) => void;
}) {
  const target = useRef<HTMLDivElement>(null);
  const [notice, setNotice] = useState(''),
    [failed, setFailed] = useState(''),
    [attempt, retry] = useState(0);
  const [ready, setReady] = useState(false);
  const job = useRef<ReturnType<PageRenderQueue['request']> | null>(null);
  const rank = useRef(priority);
  useEffect(() => {
    rank.current = priority;
    job.current?.setPriority(priority);
  }, [priority]);
  useEffect(() => {
    const stop = new AbortController(),
      el = target.current;
    if (!el) return;
    const request = queue.request(rank.current, async () => {
      try {
        const painted = await book.render(number - 1, width * ratio, stop.signal);
        if (stop.signal.aborted) {
          painted.canvas.width = 0;
          return;
        }
        onMeasure(number, { width: painted.width, height: painted.height });
        const old = el.firstElementChild;
        el.replaceChildren(painted.canvas);
        if (old instanceof HTMLCanvasElement) old.width = 0;
        setReady(true);
        setFailed('');
        setNotice(painted.warnings.join(' '));
      } catch (error) {
        if (!stop.signal.aborted)
          setFailed(error instanceof Error ? error.message : 'Could not draw this sheet.');
      }
    });
    job.current = request;
    return () => {
      stop.abort();
      request.cancel();
    };
  }, [book, number, width, ratio, queue, onMeasure, attempt]);
  useEffect(() => {
    const el = target.current;
    return () => {
      const old = el?.firstElementChild;
      if (old instanceof HTMLCanvasElement) old.width = 0;
    };
  }, []);
  return (
    <>
      <div ref={target} className='rd-paint' />
      {!ready && !failed && <span className='rd-sheet-loading'>Opening page…</span>}
      {failed && (
        <div className='rd-page-error rd-message'>
          <output>{failed}</output>
          <Button variant='outline' onClick={() => retry((n) => n + 1)}>
            Retry page
          </Button>
        </div>
      )}
      {notice && (
        <details className='rd-warning'>
          <summary>Page rendering notice</summary>
          <p>{notice}</p>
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
  const [src, setSrc] = useState('');
  useEffect(() => {
    const stop = new AbortController();
    let url = '';
    const work = queue.request(priority, async () => {
      try {
        let blob: Blob;
        if (detailWidth) {
          const { canvas } = await book.render(number - 1, detailWidth, stop.signal);
          try {
            blob = await new Promise<Blob>((resolve, reject) =>
              canvas.toBlob((b) => (b ? resolve(b) : reject(Error('Preview unavailable.')))),
            );
          } finally {
            canvas.width = 0;
          }
        } else blob = await book.thumbnail(number - 1, stop.signal);
        if (stop.signal.aborted) return;
        url = URL.createObjectURL(blob);
        setSrc(url);
      } catch {
        /* The page number still navigates when its thumb is unavailable. */
      }
    });
    return () => {
      stop.abort();
      work.cancel();
      if (url) URL.revokeObjectURL(url);
    };
  }, [book, number, queue, priority, detailWidth]);
  return <span className='rd-thumb-image'>{src && <img alt='' src={src} />}</span>;
}
