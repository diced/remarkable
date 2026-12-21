import { lazy, Suspense, useEffect, useRef, useState } from 'react';

import { Button } from '@/components/ui/button';

import { Auth } from '../auth/Auth';
import { useReaderSession } from '../auth/useReaderSession';

import { ExportWorkspace } from './ExportWorkspace';
import { Header } from './Header';
import { confirmLeave, useRoute, viewTitle } from './useRoute';

const Workspace = lazy(async () => ({ default: (await import('../library/Workspace')).Workspace }));
const DocumentViewer = lazy(async () => ({
  default: (await import('../viewer/DocumentViewer')).DocumentViewer,
}));
const ScreenShare = lazy(async () => ({ default: (await import('../screen/ScreenShare')).ScreenShare }));

export function App() {
  const session = useReaderSession();
  const library = session.connectingChatGPT ? null : session.library;
  const leaveWarning = useRef('');
  const route = useRoute(library, leaveWarning);
  const canLeave = () => confirmLeave(leaveWarning);
  const content = useRef<HTMLElement>(null);
  const title = library ? viewTitle(route, library) : session.library ? 'Connect ChatGPT' : session.title;
  useEffect(() => {
    document.title = title ? title + ' · rmcsv' : 'rmcsv';
  }, [title]);

  const [dropped, setDropped] = useState<{ id: string; files: File[] } | null>(null);
  useEffect(() => {
    // Release dropped files on every exit, including browser Back and Forward.
    if (route.doc && route.panel === 'tools') return () => setDropped(null);
  }, [route.doc, route.panel]);
  function openPanel(
    id: string,
    panel: 'export' | 'tools',
    page?: number,
    files: File[] = [],
    collection = false,
  ) {
    setDropped(files.length ? { id, files } : null);
    const query = page ? '?page=' + page + (collection ? '&collection=1' : '') : '?from=library';
    window.location.hash = '#doc/' + id + '/' + panel + query;
  }
  function goBack() {
    if (canLeave()) window.location.hash = route.backHash;
  }
  const statusClass = library
    ? 'mx-(--page-gutter) my-2 text-xs leading-relaxed text-muted-foreground'
    : 'mx-auto my-3 max-w-[23rem] px-(--page-gutter) text-xs leading-relaxed text-muted-foreground';
  const status =
    session.message || (route.missing ? 'This document is unavailable in the current revision.' : '');

  return (
    <>
      <a
        className='sr-only focus:not-sr-only focus:fixed focus:top-1 focus:left-2 focus:z-50 focus:bg-card focus:p-2'
        href='#content'
        onClick={(event) => {
          event.preventDefault();
          content.current?.focus();
        }}
      >
        Skip to content
      </a>
      <Header
        canForget={session.canForget}
        canLeave={canLeave}
        forget={() => {
          if (canLeave()) void session.forget();
        }}
        browsing={Boolean(library)}
        chatGPTConnection={session.chatGPTConnection}
        section={route.section}
        hash={route.hash}
      />
      <main className='focus:outline-none' id='content' ref={content} tabIndex={-1}>
        <Auth session={session} />
        {library && (
          <>
            <Suspense fallback={<output className={statusClass}>Opening library…</output>}>
              <div hidden={route.screen}>
                <Workspace
                  key={library.head.vault}
                  library={library}
                  route={route}
                  refresh={session.refresh}
                  refreshing={session.busy}
                  requireCurrent={session.requireCurrent}
                  signal={session.signal}
                  onExport={(doc) => openPanel(doc.id, 'export')}
                />
              </div>
            </Suspense>
            <Suspense fallback={<output className={statusClass}>Opening…</output>}>
              {route.screen && <ScreenShare library={library} signal={session.signal} onClose={goBack} />}
              {route.doc && route.panel === 'reader' && (
                <DocumentViewer
                  library={library}
                  documentID={route.doc}
                  sheet={route.sheet}
                  back={goBack}
                  onExport={(page) => openPanel(route.doc, 'export', page)}
                  onTools={(page, files, collection) =>
                    openPanel(route.doc, 'tools', page, files, collection)
                  }
                />
              )}
              {route.doc && route.panel !== 'reader' && (
                <ExportWorkspace
                  key={route.doc}
                  library={library}
                  id={route.doc}
                  page={route.page}
                  panel={route.panel}
                  collection={route.collection}
                  files={dropped?.id === route.doc ? dropped.files : []}
                  signal={session.signal}
                  requireCurrent={session.requireCurrent}
                  leaveWarning={leaveWarning}
                  close={goBack}
                />
              )}
            </Suspense>
          </>
        )}
        <div id='status' className={statusClass} hidden={!status && !session.retry}>
          <output id='message' aria-live='polite'>
            {status}
          </output>
          {session.retry && (
            <Button
              variant='outline'
              type='button'
              onClick={session.retry === 'refresh' ? session.refresh : () => window.location.reload()}
            >
              Try again
            </Button>
          )}
        </div>
      </main>
    </>
  );
}
