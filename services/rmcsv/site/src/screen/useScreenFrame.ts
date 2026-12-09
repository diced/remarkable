import { useEffect, useState } from 'react';

import type { Library } from '../library/types';

export function useScreenFrame(library: Library, signal?: AbortSignal) {
  const [status, setStatus] = useState('Waiting for tablet');
  const [image, setImage] = useState('');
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
  return { status, image };
}
