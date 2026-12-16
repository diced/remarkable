import { useEffect, useRef, useState } from 'react';

import type { Library, ScreenPath } from '../library/types';
import { ScreenConnectionError } from './native/peer';
import { ScreenFrames } from './native/ScreenFrames';

export function useScreenFrame({ liveScreen }: Library, signal?: AbortSignal) {
  const canvas = useRef<HTMLCanvasElement>(null),
    pen = useRef<HTMLSpanElement>(null);
  const [status, setStatus] = useState('Waiting for tablet');
  const [live, setLive] = useState(false);
  const [orientation, setOrientation] = useState(0);
  useEffect(() => {
    if (signal?.aborted) return;
    const session = new AbortController();
    let watching = false;
    let decoder: ScreenFrames | undefined;
    let retry: ReturnType<typeof setTimeout> | undefined;
    function clear() {
      decoder?.dispose();
      decoder = undefined;
      if (canvas.current) canvas.current.width = 0;
      if (pen.current) pen.current.hidden = true;
      setLive(false);
      setOrientation(0);
    }
    function stop() {
      session.abort();
      clearTimeout(retry);
      clear();
      setStatus('Waiting for tablet');
    }
    async function watch() {
      if (watching || document.hidden || session.signal.aborted) return;
      watching = true;
      clearTimeout(retry);
      let delay = 1200;
      let wasLive = false;
      function openDisplay(path: ScreenPath) {
        if (session.signal.aborted) return;
        clear();
        if (!canvas.current || !pen.current) throw Error('Screen display unavailable.');
        setStatus(path === 'direct' ? 'Connecting directly to tablet' : 'Connecting through server');
        const display = new ScreenFrames(canvas.current, pen.current, setOrientation, () => {
          if (session.signal.aborted || decoder !== display) return;
          wasLive = true;
          setLive(true);
          setStatus('Live');
        });
        decoder = display;
      }
      try {
        const result = await liveScreen(
          session.signal,
          async (chunk) => {
            const display = decoder;
            if (!display || session.signal.aborted) return;
            await display.receive(chunk);
            if (!session.signal.aborted && decoder === display) return display.progress;
          },
          openDisplay,
        );
        if (session.signal.aborted) return;
        clear();
        if (result === 'unsupported') {
          setStatus('Update the server and tablet proxy to use native Screen Share.');
          delay = 15_000;
        } else if (result === 'busy') {
          setStatus('Viewer limit reached. Close another viewer to connect. Retrying…');
          delay = 5000;
        } else if (result === 'ended' && wasLive) {
          setStatus('Reconnecting to tablet…');
          delay = 750;
        } else {
          setStatus('Waiting for tablet');
        }
      } catch (error) {
        if (session.signal.aborted) return;
        clear();
        setStatus(
          error instanceof ScreenConnectionError
            ? error.message + ' Retrying…'
            : 'Screen connection interrupted. Retrying…',
        );
        delay = wasLive ? 750 : 3500;
      } finally {
        watching = false;
      }
      if (!session.signal.aborted && !document.hidden) retry = setTimeout(watch, delay);
    }
    signal?.addEventListener('abort', stop, { once: true });
    // Visibility and connectivity wake idle discovery. An established stream owns its own lifetime.
    document.addEventListener('visibilitychange', watch);
    window.addEventListener('online', watch);
    void watch();
    return () => {
      document.removeEventListener('visibilitychange', watch);
      window.removeEventListener('online', watch);
      signal?.removeEventListener('abort', stop);
      stop();
    };
  }, [liveScreen, signal]);
  return { status, live, orientation, canvas, pen };
}
