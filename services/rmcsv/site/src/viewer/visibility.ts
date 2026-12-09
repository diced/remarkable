import { useSyncExternalStore } from 'react';

function subscribe(update: () => void) {
  document.addEventListener('visibilitychange', update);
  return () => document.removeEventListener('visibilitychange', update);
}

const visible = () => !document.hidden;
export const useDocumentVisible = () => useSyncExternalStore(subscribe, visible);
