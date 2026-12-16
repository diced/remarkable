import { useState, useEffect, useCallback, useRef } from 'react';

import type { Library, LibraryDocument } from '../library/types';
import { openDocument, type RenderedDocument } from '../render/pages';

import type { ReadingAnchor } from './pageLayout';
import { position, positionKey, save } from './preferences';

export function useReaderDocument(library: Library, doc: LibraryDocument, sheet: string | null) {
  const key = positionKey(library.head.vault, doc.id);
  const [book, setBook] = useState<RenderedDocument | null>(null),
    [attempt, retry] = useState(0),
    [error, setError] = useState('');
  const [restored, setRestored] = useState<ReadingAnchor>();
  const [page, setPage] = useState(1);
  const resume = useRef<ReadingAnchor | undefined>(undefined);
  const savePosition = useCallback(
    (anchor: ReadingAnchor) => {
      if (!book) return;
      resume.current = anchor;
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
        // A retry opens the same revision. Preserve the exact location even when
        // the tab started from a collected page or browser storage is unavailable.
        const prior = resume.current;
        const target = sheet && !prior ? value.pages.findIndex((p) => p.id === sheet) : -1;
        if (prior && prior.page <= value.pages.length) {
          setPage(prior.page);
          setRestored(prior);
        } else if (target >= 0) {
          setPage(target + 1);
        } else {
          const saved = position(key, value);
          setPage(saved.page);
          setRestored(saved.anchor);
        }
        setError(sheet && !prior && target < 0 ? 'This page is no longer available.' : '');
        setBook(value);
      })
      .catch((e) => {
        if (!stop.signal.aborted) setError(e instanceof Error ? e.message : 'Could not open this document.');
      });
    return () => {
      stop.abort();
      opened?.close();
    };
  }, [doc.version, key, sheet, attempt]);
  function reload() {
    setBook(null);
    setRestored(undefined);
    setError('');
    retry((n) => n + 1);
  }
  return { book, page, setPage, restored, savePosition, error, setError, reload };
}
