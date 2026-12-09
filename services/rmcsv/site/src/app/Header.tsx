import type { ChangeEvent } from 'react';
import type { Section } from './useRoute';
import { useEffect, useLayoutEffect, useRef, useState } from 'react';
import { Icon } from '../components/Icon';

const colorKey = 'paper.color-mode';
const tabs = [
  ['files', 'Library'],
  ['favorites', 'Favorites'],
  ['trash', 'Trash'],
  ['screen', 'Screen Share'],
];

function colorMode(value: string | null) {
  return value === 'light' || value === 'dark' ? value : 'system';
}

function ColorMenu({ id }: { id: string }) {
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

  return (
    <label className='color-control'>
      Color mode{' '}
      <select id={id} aria-label='Color mode' value={mode} onChange={change}>
        <option value='system'>System</option>
        <option value='light'>Light</option>
        <option value='dark'>Dark</option>
      </select>
    </label>
  );
}

interface HeaderProps {
  canForget: boolean;
  browsing: boolean;
  section: Section;
  hash: string;
  forget: () => void;
}

export function Header({ canForget, browsing, section, hash, forget }: HeaderProps) {
  const profile = useRef<HTMLDetailsElement>(null);
  useEffect(() => {
    if (profile.current) profile.current.open = false;
  }, [hash]);

  useEffect(() => {
    const menus = () =>
      document.querySelectorAll<HTMLDetailsElement>('details.row-menu[open], #profile[open]');
    const dismiss = (event: MouseEvent) => {
      if (!(event.target instanceof Node)) return;
      for (const menu of menus()) if (!menu.contains(event.target)) menu.open = false;
    };
    const escape = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') return;
      for (const menu of menus()) {
        menu.open = false;
        menu.querySelector('summary')?.focus();
      }
    };
    document.addEventListener('click', dismiss);
    document.addEventListener('keydown', escape);
    return () => {
      document.removeEventListener('click', dismiss);
      document.removeEventListener('keydown', escape);
    };
  }, []);

  return (
    <header className='app-header'>
      {browsing && (
        <nav id='destinations' className='destinations' aria-label='Main navigation'>
          {tabs.map(([id, label]) => (
            <a
              key={id}
              href={`#${id}`}
              aria-current={(hash === '#screen' ? id === 'screen' : section === id) ? 'page' : undefined}
            >
              {label}
            </a>
          ))}
        </nav>
      )}
      {canForget ? (
        <details ref={profile} id='profile' className='profile-wrap'>
          <summary className='profile-trigger' aria-label='Account menu'>
            <Icon name='ellipsis' size={19} />
          </summary>
          <div className='profile-pop'>
            <ColorMenu id='accountColor' />
            <button type='button' id='forget' onClick={forget}>
              Sign out
            </button>
          </div>
        </details>
      ) : (
        <div className='public-settings'>
          <ColorMenu id='color' />
        </div>
      )}
    </header>
  );
}
