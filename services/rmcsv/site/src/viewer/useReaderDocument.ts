import { useState, useEffect, useCallback } from 'react';

import type { Library, LibraryDocument } from '../library/types';
import { openDocument, type RenderedDocument } from '../render/pages';

import type { ReadingAnchor } from './pageLayout';
import { position, save } from './preferences';

export function useReaderDocument(library: Library, doc: LibraryDocument) {
  const key = 'position/' + library.head.vault + '/' + doc.id;
  const [book, setBook] = useState<RenderedDocument | null>(null),
    [attempt, retry] = useState(0),
    [error, setError] = useState('');
  const [restored, setRestored] = useState<ReadingAnchor>();
  const [page, setPage] = useState(1);
  const savePosition = useCallback(
    (anchor: ReadingAnchor) => {
      if (!book) return;
      const i = anchor.page - 1;
      save(
        key,
        JSON.stringify({
          ...anchor,
          id: book.pages[i]?.id,
          previous: book.pages[i - 1]?.id,
          next: book.pages[i + 1]?.id,
        }),
      );
    },
    [book, key],
  );
  useEffect(() => {
    const stop = new AbortController();
    let opened: RenderedDocument | undefined;
    void openDocument(library, doc, stop.signal)
      .then((value) => {
        opened = value;
        if (stop.signal.aborted) {
          value.close();
          return;
        }
        const saved = position(key, value);
        setPage(saved.page);
        setRestored(saved.anchor);
        setError('');
        setBook(value);
      })
      .catch((e) => {
        if (!stop.signal.aborted) setError(e instanceof Error ? e.message : 'Could not open this document.');
      });
    return () => {
      stop.abort();
      opened?.close();
    };
  }, [library, doc, key, attempt]);
  function reload() {
    setError('');
    retry((n) => n + 1);
  }
  return { book, page, setPage, restored, savePosition, error, setError, reload };
}
