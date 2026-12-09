import { lazy, Suspense, useRef, useState } from 'react';
import { Auth } from '../auth/Auth';
import { useReaderSession } from '../auth/useReaderSession';
import { Workspace } from '../library/Workspace';
import type { DownloadFormat, LibraryDocument } from '../library/types';
import CollectPage from '../pdf-tools/CollectPage';
const DocumentViewer = lazy(async () => ({
  default: (await import('../viewer/DocumentViewer')).DocumentViewer,
}));
const ExportPanel = lazy(async () => ({ default: (await import('../export/ExportPanel')).ExportPanel }));
const ScreenShare = lazy(async () => ({ default: (await import('../screen/ScreenShare')).ScreenShare }));
const ToolsView = lazy(() => import('../pdf-tools/ToolsView'));
import { Header } from './Header';
import { useRoute } from './useRoute';

function saveDownload(blob: Blob, filename: string) {
  const url = URL.createObjectURL(blob);
  const link = document.createElement('a');
  try {
    link.href = url;
    link.download = filename;
    document.body.append(link);
    link.click();
  } finally {
    link.remove();
    setTimeout(() => URL.revokeObjectURL(url), 30_000);
  }
}

export function App() {
  const session = useReaderSession();
  const { library } = session;
  const route = useRoute(library);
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
    session.setMessage('Verifying download…');
    try {
      await session.requireCurrent();
      signal.throwIfAborted();
      const blob = await library.download(doc.id, format, signal);
      signal.throwIfAborted();
      await session.requireCurrent();
      signal.throwIfAborted();
      const filename =
        doc.title
          .replace(/[^\p{L}\p{N}\s_()-]/gu, '_')
          .trim()
          .slice(0, 100) || 'notebook';
      const extension = format === true ? '.pdf' : format === 'epub' ? '.epub' : '.rmdoc';
      saveDownload(blob, filename + extension);
      session.setMessage('Download ready.');
    } catch (error) {
      if (!signal.aborted) session.report(error);
    } finally {
      exporting.current = false;
    }
  }

  const status =
    session.message || (route.missing ? 'This document is unavailable in the current revision.' : '');

  return (
    <>
      <a
        className='skip-link'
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
      <main id='content' ref={content} tabIndex={-1}>
        <Auth session={session} />
        {library && (
          <>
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
            <Suspense fallback={<output className='app-status'>Opening…</output>}>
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
              {route.doc && route.panel === 'export' && (
                <ExportPanel
                  key={route.doc}
                  library={library}
                  documentID={route.doc}
                  currentPage={route.page}
                  sessionSignal={session.signal}
                  requireCurrent={session.requireCurrent}
                  onClose={closePanel}
                  onTools={() => openPanel(route.doc, 'tools', route.page)}
                />
              )}
              {route.doc && route.panel === 'tools' && (
                <ToolsView
                  key={route.doc}
                  library={library}
                  id={route.doc}
                  page={route.page}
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
        <div id='status' className='app-status' hidden={!status && !session.retry}>
          <output id='message' aria-live='polite'>
            {status}
          </output>
          {session.retry && (
            <button type='button' className='workspace-button' onClick={() => window.location.reload()}>
              Try again
            </button>
          )}
        </div>
      </main>
    </>
  );
}
