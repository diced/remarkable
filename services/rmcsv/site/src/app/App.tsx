import { lazy, Suspense, useRef, useState } from 'react';

import { Button } from '@/components/ui/button';

import { Auth } from '../auth/Auth';
import { useReaderSession } from '../auth/useReaderSession';
import type { DownloadFormat, LibraryDocument } from '../library/types';
import CollectPage from '../pdf-tools/CollectPage';
import { fileStem } from '../library/download';
import { exportMessages, useFileExport } from '../export/useFileExport';

import { ExportWorkspace } from './ExportWorkspace';
import { Header } from './Header';
import { useRoute } from './useRoute';

const Workspace = lazy(async () => ({ default: (await import('../library/Workspace')).Workspace }));
const DocumentViewer = lazy(async () => ({
  default: (await import('../viewer/DocumentViewer')).DocumentViewer,
}));
const ScreenShare = lazy(async () => ({ default: (await import('../screen/ScreenShare')).ScreenShare }));

export function App() {
  const session = useReaderSession();
  const { library } = session;
  const route = useRoute(library);
  const { exportFile, shareDialog } = useFileExport();
  const exporting = useRef(false);
  const content = useRef<HTMLElement>(null);

  const [dropped, setDropped] = useState<{ id: string; files: File[] } | null>(null);
  function openPanel(
    id: string,
    panel: 'export' | 'tools',
    page = 1,
    files: File[] = [],
    collection = false,
  ) {
    setDropped(files.length ? { id, files } : null);
    window.location.hash = '#doc/' + id + '/' + panel + '?page=' + page + (collection ? '&collection=1' : '');
  }
  function closePanel() {
    setDropped(null);
    window.location.hash = '#doc/' + route.doc;
  }
  async function download(doc: LibraryDocument, format: DownloadFormat) {
    const { signal } = session;
    if (!library || exporting.current || signal.aborted) return;
    exporting.current = true;
    session.setMessage('Preparing export…');
    try {
      await session.requireCurrent();
      signal.throwIfAborted();
      const blob = await library.download(doc.id, format, signal);
      const filename = fileStem(doc.title);
      const extension = format === true ? '.pdf' : format === 'epub' ? '.epub' : '.rmdoc';
      const outcome = await exportFile(blob, filename + extension, signal, session.requireCurrent);
      signal.throwIfAborted();
      session.setMessage(exportMessages[outcome]);
    } catch (error) {
      if (!signal.aborted) session.report(error);
    } finally {
      exporting.current = false;
    }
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
        forget={session.forget}
        browsing={Boolean(library)}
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
                  download={download}
                  signal={session.signal}
                  onExport={(doc) => openPanel(doc.id, 'export')}
                />
              </div>
            </Suspense>
            <Suspense fallback={<output className={statusClass}>Opening…</output>}>
              {route.screen && (
                <ScreenShare
                  library={library}
                  signal={session.signal}
                  onClose={() => {
                    window.location.hash = route.backHash;
                  }}
                />
              )}
              {route.doc && route.panel === 'reader' && (
                <DocumentViewer
                  library={library}
                  documentID={route.doc}
                  back={() => {
                    window.location.hash = route.backHash;
                  }}
                  download={download}
                  onExport={(page) => openPanel(route.doc, 'export', page)}
                  onTools={(page, files) => openPanel(route.doc, 'tools', page, files)}
                  renderCollection={(pages, index) => (
                    <CollectPage
                      session={library}
                      page={index + 1}
                      doc={{
                        id: route.doc,
                        name: library.docs.get(route.doc)!.title,
                        version: library.head.signature,
                        pages,
                      }}
                      open={() => openPanel(route.doc, 'tools', index + 1, [], true)}
                    />
                  )}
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
                  close={closePanel}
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
      {library && shareDialog}
    </>
  );
}
