import type { Library, LibraryDocument } from '../library/types';
import type { Page } from '../viewer/pages';
import { openDocument, type RenderedDocument } from '../render/pages';
import { saveLibraryPDF } from '../library/changes';
import type { LocalPDF } from './pdfToolsEngine';

export interface CollectionDocument {
  id: string;
  name: string;
  version: string;
  pages: readonly Page[];
}

export interface Notebook extends CollectionDocument {
  entry: LibraryDocument;
  book: RenderedDocument;
  pageCount: number;
  annotated: (index: number, signal: AbortSignal) => Promise<boolean>;
  preview: LocalPDF;
}

export function toolsSession(library: Library, signal: AbortSignal, requireCurrent: () => Promise<void>) {
  const sources = new Map<string, Promise<Notebook>>();
  async function load(id: string): Promise<Notebook> {
    signal.throwIfAborted();
    const entry = library.docs.get(id);
    if (!entry || entry.kind === 'folder' || entry.trash) throw Error('This document is unavailable.');
    const document = await openDocument(library, entry, signal);
    if (signal.aborted) {
      document.close();
      signal.throwIfAborted();
    }
    const count = document.pages.length;
    return {
      entry,
      book: document,
      id,
      name: entry.title,
      version: library.head.signature,
      pages: document.pages,
      pageCount: count,
      annotated: document.hasAnnotations,
      preview: {
        count,
        dispose: () => document.close(),
        async thumbnail(page, request) {
          const lifetime = AbortSignal.any([signal, request]);
          const { canvas } = await document.render(page - 1, 320, lifetime);
          try {
            lifetime.throwIfAborted();
            return await new Promise<Blob>((resolve, reject) =>
              canvas.toBlob(
                (blob) => (blob ? resolve(blob) : reject(Error('Page preview unavailable.'))),
                'image/png',
              ),
            );
          } finally {
            canvas.width = canvas.height = 0;
          }
        },
      },
    };
  }
  return {
    library,
    signal,
    requireCurrent,
    open(id: string) {
      let pending = sources.get(id);
      if (!pending) {
        pending = load(id).catch((error) => {
          sources.delete(id);
          throw error;
        });
        sources.set(id, pending);
      }
      return pending;
    },
    release(id: string) {
      const pending = sources.get(id);
      sources.delete(id);
      void pending?.then(
        (notebook) => notebook.book.close(),
        () => {},
      );
    },
    upload: (file: File, parent: string, request: AbortSignal) =>
      saveLibraryPDF(library.submitChange, file, parent, AbortSignal.any([signal, request])),
  };
}

export type ToolsSession = ReturnType<typeof toolsSession>;
