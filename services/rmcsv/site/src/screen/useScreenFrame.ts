import { useEffect, useRef, useState } from 'react';

import type { Library } from '../library/types';
import { ScreenConnectionError } from './native/peer';
import { ScreenFrames } from './native/ScreenFrames';

export function useScreenFrame(library: Library, signal?: AbortSignal) {
  const canvas = useRef<HTMLCanvasElement>(null),
    pen = useRef<HTMLSpanElement>(null);
  const [status, setStatus] = useState('Waiting for tablet');
  const [image, setImage] = useState('');
  const [live, setLive] = useState(false);
  const [orientation, setOrientation] = useState(0);
  useEffect(() => {
    let current: AbortController | undefined, decoder: ScreenFrames | undefined;
    let url = '',
      after = 0,
      supported = true,
      retryDirectAt = 0;
    let timer: ReturnType<typeof setTimeout> | undefined, expiry: ReturnType<typeof setTimeout> | undefined;
    function clear() {
      clearTimeout(expiry);
      if (url) URL.revokeObjectURL(url);
      url = '';
      after = 0;
      setImage('');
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
      clearTimeout(timer);
      clear();
    }
    async function poll(run: AbortController) {
      const ok = () => !run.signal.aborted && current === run;
      let delay = 1200;
      try {
        if (supported && Date.now() >= retryDirectAt) {
          const outcome = await library.liveScreen(
            run.signal,
            async (chunk) => {
              if (ok() && decoder) await decoder.receive(chunk);
            },
            () => {
              if (!ok()) return;
              clear();
              if (!canvas.current || !pen.current) throw Error('Screen display unavailable.');
              decoder = new ScreenFrames(canvas.current, pen.current, setOrientation, () => {
                if (ok()) {
                  setLive(true);
                  setStatus('Live');
                }
              });
              setStatus('Connecting to tablet');
            },
          );
          if (!ok()) return;
          if (outcome === 'ended' || outcome === 'idle') {
            clear();
            setStatus('Waiting for tablet');
            return;
          }
          supported = outcome !== 'unsupported';
        }
        const result = await library.screen(after, run.signal);
        if (!ok()) return;
        if (result.kind === 'frame') {
          // Keep a working fallback visible for this share. Try WebRTC again when it ends.
          if (retryDirectAt) retryDirectAt = Date.now() + 25_000;
          clear();
          url = URL.createObjectURL(result.png);
          after = result.stamp;
          setImage(url);
          setStatus('Live · snapshot mode');
          expiry = setTimeout(
            () => {
              clear();
              setStatus('Waiting for tablet');
            },
            Math.max(0, after + 20_000 - Date.now()),
          );
        } else if (result.kind === 'idle') {
          if (after) retryDirectAt = 0;
          clear();
          setStatus(Date.now() < retryDirectAt ? 'Connecting in snapshot mode' : 'Waiting for tablet');
        }
      } catch (error) {
        if (!ok()) return;
        clear();
        const networkError = error instanceof ScreenConnectionError;
        if (networkError) {
          retryDirectAt = Date.now() + 60_000;
          setStatus('WebRTC unavailable · connecting in snapshot mode');
          delay = 0;
        } else {
          setStatus('Reconnecting');
          delay = 1500;
        }
      } finally {
        if (ok()) timer = setTimeout(() => void poll(run), delay);
      }
    }
    function visibility() {
      stop();
      if (signal?.aborted) return;
      if (document.hidden) {
        setStatus('Paused while this tab is hidden');
        return;
      }
      setStatus('Waiting for tablet');
      retryDirectAt = 0;
      current = new AbortController();
      void poll(current);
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
  return { status, image, live, orientation, canvas, pen };
}
