import type { Library, LibraryDocument } from '../library/types';
import type { Page } from '../viewer/pages';
import { openDocument, type RenderedDocument } from '../render/pages';
import { saveLibraryPDF } from '../library/changes';
import type { LocalPDF } from './pdfToolsEngine';

export interface CollectionDocument {
  id: string;
  name: string;
  pages: readonly Page[];
}

export interface Notebook extends CollectionDocument {
  entry: LibraryDocument;
  book: RenderedDocument;
  pageCount: number;
  preview: LocalPDF;
}

export function toolsSession(library: Library, signal: AbortSignal, requireCurrent: () => Promise<void>) {
  async function open(id: string, request = signal): Promise<Notebook> {
    request.throwIfAborted();
    const entry = library.docs.get(id);
    if (!entry || entry.kind === 'folder' || entry.trash) throw Error('This document is unavailable.');
    // LocalPreviews owns one byte budget across all of the editor's source files.
    const document = await openDocument(library, entry, request, { cacheThumbnails: false });
    if (request.aborted) {
      document.close();
      request.throwIfAborted();
    }
    const count = document.pages.length;
    return {
      entry,
      book: document,
      id,
      name: entry.title,
      pages: document.pages,
      pageCount: count,
      preview: {
        count,
        dispose: () => document.close(),
        thumbnail: (page, request) => document.thumbnail(page - 1, request, 320),
      },
    };
  }
  return {
    library,
    signal,
    requireCurrent,
    open,
    upload: (file: File, parent: string, request: AbortSignal) =>
      saveLibraryPDF(library.submitChange, file, parent, AbortSignal.any([signal, request])),
  };
}

export type ToolsSession = ReturnType<typeof toolsSession>;
