import { useSyncExternalStore } from 'react';

const displayDensity = () => window.devicePixelRatio || 1;

function watchDisplayDensity(update: () => void) {
  const resolution = () => window.matchMedia('(resolution: ' + displayDensity() + 'dppx)');
  let query = resolution();
  function changed() {
    query.removeEventListener('change', changed);
    query = resolution();
    query.addEventListener('change', changed);
    update();
  }
  query.addEventListener('change', changed);
  return () => query.removeEventListener('change', changed);
}

export const useDisplayDensity = () => useSyncExternalStore(watchDisplayDensity, displayDensity);
