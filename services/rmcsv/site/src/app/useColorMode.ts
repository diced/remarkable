import { useEffect, useLayoutEffect, useState, type ChangeEvent } from 'react';
const colorKey = 'paper.color-mode';
function colorMode(value: string | null) {
  return value === 'light' || value === 'dark' ? value : 'system';
}

export function useColorMode() {
  const [mode, setMode] = useState(() => {
    try {
      return colorMode(localStorage.getItem(colorKey));
    } catch {
      return 'system';
    }
  });

  useLayoutEffect(() => {
    const preference = window.matchMedia('(prefers-color-scheme: dark)');
    const apply = () =>
      document.documentElement.classList.toggle(
        'dark',
        mode === 'dark' || (mode === 'system' && preference.matches),
      );
    apply();
    preference.addEventListener('change', apply);
    return () => preference.removeEventListener('change', apply);
  }, [mode]);

  useEffect(() => {
    const sync = (event: StorageEvent) => {
      if (event.key === colorKey || event.key === null) setMode(colorMode(event.newValue));
    };
    window.addEventListener('storage', sync);
    return () => window.removeEventListener('storage', sync);
  }, []);

  function change(event: ChangeEvent<HTMLSelectElement>) {
    const next = colorMode(event.target.value);
    setMode(next);
    try {
      localStorage.setItem(colorKey, next);
    } catch {
      /* Storage may be unavailable. */
    }
  }

  return { mode, change };
}
