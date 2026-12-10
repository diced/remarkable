import { useEffect, useRef, useState, useMemo } from 'react';

import type { Library } from '../library/types';
import { openDocument, type RenderedDocument } from '../render/pages';

import { exportMessages, useFileExport } from './useFileExport';
import { exportDocument, type ExportResult } from './documentExport';
import { selectedPages, annotatedSelection } from './selection';
import {
  fromURL,
  updateURL,
  initial,
  displayPage,
  errorText,
  type Options,
  type Revision,
} from './exportOptions';

type ExportJobProps = {
  library: Library;
  documentID: string;
  currentPage: number;
  sessionSignal: AbortSignal;
  requireCurrent: () => Promise<void>;
  remember: (revision: Revision) => Revision | undefined;
};
export function useDocumentExport({
  library,
  documentID,
  currentPage,
  sessionSignal,
  requireCurrent,
  remember,
}: ExportJobProps) {
  const doc = library.docs.get(documentID);
  const { exportFile, shareDialog } = useFileExport();
  const [options, setOptions] = useState<Options>(initial);
  const [source, setSource] = useState<{ book: RenderedDocument; revision: Revision } | null>(null);
  const [loading, setLoading] = useState(true),
    [notice, setNotice] = useState(''),
    [loadError, setLoadError] = useState('');
  const [busy, setBusy] = useState(false),
    [exported, setExported] = useState(false);
  const running = useRef<AbortController | null>(null),
    cached = useRef<ExportResult | null>(null);
  const [marked, setMarked] = useState<{ source: RenderedDocument; pages: number[]; error: string } | null>(
    null,
  );
  useEffect(() => {
    const stop = new AbortController(),
      signal = AbortSignal.any([stop.signal, sessionSignal]);
    let opened: RenderedDocument | undefined;
    if (doc)
      void (async () => {
        try {
          opened = await openDocument(library, doc, signal);
          if (signal.aborted) {
            opened.close();
            return;
          }
          const ids = opened.pages.map((p) => p.id);
          // Without unique stable sheet IDs only the signed revision identifies the selection.
          const stable = ids.every((id) => /^[a-f0-9-]{36}$/i.test(id)) && new Set(ids).size === ids.length;
          const data = new TextEncoder().encode(JSON.stringify(ids));
          const hash = stable
            ? Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256', data)), (v) =>
                v.toString(16).padStart(2, '0'),
              ).join('')
            : library.head.manifest;
          signal.throwIfAborted();
          const fresh = { order: hash, ids };
          const previous = remember(fresh);
          setOptions(fromURL(fresh, stable ? previous : undefined));
          setSource({ book: opened, revision: fresh });
        } catch (error) {
          if (!signal.aborted) setLoadError(errorText(error));
        } finally {
          if (!signal.aborted) setLoading(false);
        }
      })();
    return () => {
      stop.abort();
      const job = running.current;
      running.current = null;
      job?.abort();
      cached.current = null;
      opened?.close();
    };
  }, [library, doc, sessionSignal, remember, currentPage]);
  const current = displayPage(
    currentPage || (source?.book.initialPage ?? 0) + 1,
    source?.book.pages.length ?? 1,
  );
  useEffect(() => {
    if (!source) return;
    const timer = window.setTimeout(() => {
      try {
        updateURL(options, source.revision, current, documentID);
      } catch {
        /* Browser history can be rate limited. */
      }
    }, 100);
    return () => clearTimeout(timer);
  }, [options, source, current, documentID]);

  const count = source?.book.pages.length ?? 0;
  const whole = ['rmdoc', 'epub', 'original-pdf'].includes(options.format);
  const scan = !!source && !whole && options.mode === 'annotated';
  const verified = source && marked?.source === source.book ? marked : null;
  const scanComplete = verified?.error === '';
  useEffect(() => {
    if (!source || !scan || scanComplete) return;
    const stop = new AbortController(),
      signal = AbortSignal.any([stop.signal, sessionSignal]);
    void (async () => {
      const pages: number[] = [];
      try {
        for (const [i, page] of source.book.pages.entries()) {
          signal.throwIfAborted();
          if (page.annotated && (await source.book.hasAnnotations(i, signal))) pages.push(i + 1);
        }
        signal.throwIfAborted();
        setMarked({ source: source.book, pages, error: '' });
      } catch (error) {
        if (!signal.aborted) setMarked({ source: source.book, pages: [], error: errorText(error) });
      }
    })();
    return () => stop.abort();
  }, [source, scan, sessionSignal, scanComplete]);
  const { mode, before, after, text } = options;
  const selection = useMemo(() => {
    if (mode === 'annotated') return annotatedSelection(verified?.pages ?? [], count, before, after);
    return selectedPages(mode === 'current' ? String(current) : mode === 'all' ? 'all' : text, count);
  }, [mode, before, after, text, current, count, verified]);

  function change(patch: Partial<Options>) {
    cached.current = null;
    setExported(false);
    setNotice('');
    setOptions((x) => ({ ...x, review: false, ...patch }));
  }
  async function start() {
    if (!doc || running.current || (!whole && (!selection?.size || options.review))) return;
    const cancel = new AbortController();
    running.current = cancel;
    const signal = AbortSignal.any([sessionSignal, cancel.signal]);
    setBusy(true);
    try {
      await requireCurrent();
      signal.throwIfAborted();
      if (!cached.current) {
        setNotice('Preparing export…');
        const prepared = await exportDocument(
          library,
          doc,
          source?.book ?? null,
          options.format,
          [...(selection ?? [])],
          signal,
          (done, total) => {
            if (!signal.aborted) setNotice('Preparing page ' + done + ' of ' + total + '…');
          },
        );
        signal.throwIfAborted();
        if (running.current !== cancel) return;
        cached.current = prepared;
      }
      const result = cached.current;
      const outcome = await exportFile(result.blob, result.filename, signal, requireCurrent);
      signal.throwIfAborted();
      setExported(outcome !== 'cancelled');
      setNotice([exportMessages[outcome], ...result.warnings].join(' '));
    } catch (error) {
      if (!sessionSignal.aborted && running.current === cancel)
        setNotice(cancel.signal.aborted ? 'Export cancelled.' : errorText(error));
    } finally {
      if (running.current === cancel) {
        running.current = null;
        setBusy(false);
      }
    }
  }
  const available = useMemo(() => (doc ? library.files(doc.id) : []), [library, doc]);
  return {
    doc,
    source,
    options,
    current,
    change,
    count,
    whole,
    scan,
    verified,
    selection,
    loading,
    loadError,
    notice,
    busy,
    exported,
    shareDialog,
    start,
    cancel: () => running.current?.abort(),
    available,
  };
}
