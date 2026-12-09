import { useEffect, useRef, useState } from 'react';
import type { Library } from '../library/types';
import './screen.css';
export function ScreenShare({
  library,
  signal,
  onClose,
}: {
  library: Library;
  signal?: AbortSignal;
  onClose: () => void;
}) {
  const [status, setStatus] = useState('Waiting for tablet');
  const [image, setImage] = useState('');
  const [rotate, setRotate] = useState(0);
  const panel = useRef<HTMLElement>(null);
  useEffect(() => {
    const stop = new AbortController();
    const active = signal ? AbortSignal.any([signal, stop.signal]) : stop.signal;
    let url = '',
      after = 0,
      timer: ReturnType<typeof setTimeout> | undefined,
      expiration: ReturnType<typeof setTimeout> | undefined;
    const clear = () => {
      if (url) URL.revokeObjectURL(url);
      url = '';
      after = 0;
      setImage('');
    };
    let polling = false;
    async function poll() {
      if (active.aborted || polling) return;
      if (document.hidden) {
        clear();
        setStatus('Paused while this tab is hidden');
        return;
      }
      polling = true;
      try {
        const result = await library.screen(after, active);
        if (active.aborted || document.hidden) return;
        if (result.kind === 'frame') {
          clear();
          clearTimeout(expiration);
          url = URL.createObjectURL(result.png);
          after = result.stamp;
          setImage(url);
          setStatus('Live');
          expiration = setTimeout(
            () => {
              clear();
              setStatus('Waiting for tablet');
            },
            Math.max(0, result.stamp + 20_000 - Date.now()),
          );
        } else if (result.kind === 'idle') {
          clear();
          setStatus('Waiting for tablet');
        }
      } catch {
        if (active.aborted) return;
        clear();
        setStatus('Reconnecting');
      } finally {
        polling = false;
        if (!active.aborted && !document.hidden) timer = setTimeout(poll, 1500);
      }
    }
    const visibility = () => {
      clearTimeout(timer);
      if (document.hidden) {
        clear();
        setStatus('Paused while this tab is hidden');
      } else void poll();
    };
    const abort = () => {
      clearTimeout(timer);
      clearTimeout(expiration);
      clear();
    };
    active.addEventListener('abort', abort, { once: true });
    document.addEventListener('visibilitychange', visibility);
    void poll();
    return () => {
      document.removeEventListener('visibilitychange', visibility);
      active.removeEventListener('abort', abort);
      stop.abort();
      abort();
    };
  }, [library, signal]);
  return (
    <section className='screen-share' ref={panel} aria-label='Screen Share'>
      <header>
        <div>
          <h1>Screen Share</h1>
          <output>{status}</output>
        </div>
        <div className='screen-actions'>
          <button type='button' disabled={!image} onClick={() => setRotate((r) => (r + 1) % 4)}>
            Rotate
          </button>
          {document.fullscreenEnabled && (
            <button
              type='button'
              onClick={() => {
                const action = document.fullscreenElement
                  ? document.exitFullscreen()
                  : panel.current?.requestFullscreen();
                void action?.catch(() => {});
              }}
            >
              Fullscreen
            </button>
          )}
          <button type='button' onClick={onClose}>
            Close
          </button>
        </div>
      </header>
      {image ? (
        <div className={'screen-stage turn-' + rotate}>
          <img src={image} alt='Live reMarkable display' />
        </div>
      ) : (
        <div className='screen-wait'>
          <h2>Share your tablet screen</h2>
          <p>
            Run <code>rmcsv-proxy screen</code> on the tablet. Press Ctrl-C there to end sharing.
          </p>
        </div>
      )}
    </section>
  );
}
