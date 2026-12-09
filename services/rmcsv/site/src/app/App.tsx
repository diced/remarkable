import { useRef } from 'react';
import { Auth } from '../auth/Auth';
import { useReaderSession } from '../auth/useReaderSession';
import { Workspace } from '../library/Workspace';
import type { DownloadFormat, LibraryDocument } from '../library/types';
import { DocumentViewer } from '../viewer/DocumentViewer';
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
            <Workspace
              key={library.head.vault}
              library={library}
              route={route}
              refresh={session.refresh}
              refreshing={session.busy}
              download={download}
            />
            {route.doc && (
              <DocumentViewer
                library={library}
                documentID={route.doc}
                back={() => {
                  window.location.hash = route.backHash;
                }}
                download={download}
              />
            )}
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
