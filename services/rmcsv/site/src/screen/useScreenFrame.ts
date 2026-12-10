import { useEffect, useRef, useState } from 'react';

import type { Library, ScreenPath } from '../library/types';
import { ScreenConnectionError } from './native/peer';
import { ScreenFrames } from './native/ScreenFrames';

export function useScreenFrame(library: Library, signal?: AbortSignal) {
  const canvas = useRef<HTMLCanvasElement>(null),
    pen = useRef<HTMLSpanElement>(null);
  const [status, setStatus] = useState('Waiting for tablet');
  const [live, setLive] = useState(false);
  const [orientation, setOrientation] = useState(0);
  useEffect(() => {
    let current: AbortController | undefined, decoder: ScreenFrames | undefined;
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
      current?.abort();
      current = undefined;
      clearTimeout(retry);
      clear();
    }
    async function watch(run: AbortController) {
      const ok = () => !run.signal.aborted && current === run;
      let delay = 1200;
      function openDisplay(path: ScreenPath) {
        if (!ok()) return;
        clear();
        if (!canvas.current || !pen.current) throw Error('Screen display unavailable.');
        setStatus(path === 'direct' ? 'Connecting directly to tablet' : 'Connecting through server');
        decoder = new ScreenFrames(canvas.current, pen.current, setOrientation, () => {
          if (ok()) {
            setLive(true);
            setStatus(path === 'direct' ? 'Live · WebRTC' : 'Live · encrypted relay');
          }
        });
      }
      try {
        const result = await library.liveScreen(
          run.signal,
          async (chunk) => {
            const display = decoder;
            if (!display || !ok()) return false;
            await display.receive(chunk);
            return ok() && decoder === display && display.live;
          },
          openDisplay,
        );
        if (!ok()) return;
        clear();
        if (result === 'unsupported') {
          setStatus('Update the server and tablet proxy to use native Screen Share.');
          delay = 15_000;
        } else {
          setStatus('Waiting for tablet');
        }
      } catch (error) {
        if (!ok()) return;
        clear();
        setStatus(
          error instanceof ScreenConnectionError
            ? error.message + ' Retrying…'
            : 'Screen connection interrupted. Retrying…',
        );
        delay = 3500;
      }
      if (ok()) retry = setTimeout(() => void watch(run), delay);
    }
    function visibility() {
      stop();
      if (signal?.aborted) return;
      if (document.hidden) {
        setStatus('Paused while this tab is hidden');
        return;
      }
      setStatus('Waiting for tablet');
      current = new AbortController();
      void watch(current);
    }
    signal?.addEventListener('abort', stop, { once: true });
    document.addEventListener('visibilitychange', visibility);
    visibility();
    return () => {
      document.removeEventListener('visibilitychange', visibility);
      signal?.removeEventListener('abort', stop);
      stop();
    };
  }, [library, signal]);
  return { status, live, orientation, canvas, pen };
}
