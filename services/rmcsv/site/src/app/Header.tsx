import { lazy, Suspense } from 'react';

import type { ReaderSession } from '../auth/useReaderSession';
import type { Section } from './useRoute';
import { useColorMode } from './useColorMode';

const AccountMenu = lazy(() => import('./AccountMenu'));
const tabs = [
  ['files', 'Library'],
  ['favorites', 'Favorites'],
  ['trash', 'Trash'],
  ['screen', 'Screen Share'],
] as const;
interface HeaderProps {
  canForget: boolean;
  browsing: boolean;
  section: Section;
  hash: string;
  canLeave: () => boolean;
  forget: () => void;
  chatGPTConnection: ReaderSession['chatGPTConnection'];
}

export function Header({
  canForget,
  browsing,
  section,
  hash,
  canLeave,
  forget,
  chatGPTConnection,
}: HeaderProps) {
  const { mode, change } = useColorMode();
  const colorControl = (
    <label className='flex items-center gap-2 text-xs text-muted-foreground'>
      Color mode
      <select
        className='ms-auto bg-card p-1 text-foreground'
        aria-label='Color mode'
        value={mode}
        onChange={change}
      >
        <option value='system'>System</option>
        <option value='light'>Light</option>
        <option value='dark'>Dark</option>
      </select>
    </label>
  );
  return (
    <header className='relative z-20 flex h-(--mast-height) items-center justify-between gap-2 border-b border-border bg-card px-(--page-gutter) max-[350px]:gap-1 max-[350px]:px-1.5'>
      {browsing && (
        <nav
          className='flex h-full min-w-0 items-stretch gap-[clamp(.55rem,1.7vw,1.5rem)] overflow-x-auto max-[350px]:gap-1.5'
          aria-label='Main navigation'
        >
          {tabs.map(([id, label]) => (
            <a
              key={id}
              href={'#' + id}
              onClick={(event) => {
                if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
                if (!canLeave()) event.preventDefault();
              }}
              className='inline-flex items-center whitespace-nowrap border-b-2 border-transparent text-[.8rem] tracking-tight max-[350px]:text-xs text-muted-foreground hover:text-foreground aria-[current=page]:border-primary aria-[current=page]:text-foreground'
              aria-current={(hash === '#screen' ? id === 'screen' : section === id) ? 'page' : undefined}
            >
              {label}
            </a>
          ))}
        </nav>
      )}
      <div className='ms-auto'>
        {canForget ? (
          <Suspense fallback={colorControl}>
            <AccountMenu
              key={hash}
              forget={forget}
              chatGPTConnection={browsing ? chatGPTConnection : undefined}
            >
              {colorControl}
            </AccountMenu>
          </Suspense>
        ) : (
          colorControl
        )}
      </div>
    </header>
  );
}
