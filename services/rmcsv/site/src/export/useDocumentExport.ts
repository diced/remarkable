import { useEffect, useRef, useState, useMemo } from 'react';

import { sha256Hex } from '../protocol/crypto';
import { position, positionKey } from '../viewer/preferences';
import { fileStem } from '../library/download';
import type { Library } from '../library/types';
import { openDocument, type RenderedDocument } from '../render/pages';

import { exportMessages, useFileExport } from './useFileExport';
import { exportDocument, type ExportResult } from './documentExport';
import { parsePages, annotatedSelection, PageSelection } from './selection';
import {
  fromURL,
  formats,
  scheduleURL,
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
  // The panel is keyed by the file revision. Keep its pages and export job alive
  // while unrelated uploads, renames and tablet publications refresh the catalog.
  const [snapshot] = useState(library);
  const doc = snapshot.docs.get(documentID);
  // Pending renames keep the file revision. A new signed revision gets its
  // own panel, so never label the old pages with that revision's title.
  const latest = library.docs.get(documentID);
  const displayed = latest && latest.version !== doc?.version ? doc : latest;
  const available = useMemo(() => {
    const files = doc ? snapshot.files(doc.id) : [];
    return Object.entries(formats).filter(([key]) => {
      if (key === 'epub') return files.includes(documentID + '.epub');
      if (key === 'original-pdf') return files.includes(documentID + '.pdf');
      return true;
    });
  }, [snapshot, doc, documentID]);
  const { exportFile, shareDialog } = useFileExport();
  const [options, setOptions] = useState<Options>(initial);
  const [source, setSource] = useState<{ book: RenderedDocument; revision: Revision } | null>(null);
  const [loading, setLoading] = useState(true),
    [notice, setNotice] = useState(''),
    [loadError, setLoadError] = useState('');
  const [busy, setBusy] = useState(false),
    [exported, setExported] = useState(false);
  const running = useRef<AbortController | null>(null),
    cached = useRef<(ExportResult & { stem: string }) | null>(null);
  const [scanProgress, setScanProgress] = useState('');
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
          opened = await openDocument(snapshot, doc, signal);
          if (signal.aborted) {
            opened.close();
            return;
          }
          const ids = opened.pages.map((p) => p.id);
          // Without unique stable sheet IDs only the signed revision identifies the selection.
          const stable = ids.every((id) => /^[a-f0-9-]{36}$/i.test(id)) && new Set(ids).size === ids.length;
          const hash = stable ? await sha256Hex(new TextEncoder().encode(JSON.stringify(ids))) : doc.version;
          signal.throwIfAborted();
          const fresh = { order: hash, ids };
          const previous = remember(fresh);
          const restored = fromURL(fresh, previous, stable);
          if (!available.some(([key]) => key === restored.format)) restored.format = initial.format;
          setOptions(restored);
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
  }, [snapshot, doc, sessionSignal, remember, available]);
  const current = useMemo(() => {
    if (!source) return 1;
    // Opening Export from the file list has no explicit page. Resume where the reader would.
    const page = currentPage || position(positionKey(library.head.vault, documentID), source.book).page;
    return displayPage(page, source.book.pages.length);
  }, [currentPage, source, library.head.vault, documentID]);
  useEffect(() => {
    if (source) return scheduleURL(options, source.revision, current, documentID, remember);
  }, [options, source, current, documentID, remember]);

  const count = source?.book.pages.length ?? 0;
  const whole = ['rmdoc', 'epub', 'original-pdf'].includes(options.format);
  const scan = !!source && !whole && options.mode === 'annotated';
  const verified = source && marked?.source === source.book ? marked : null;
  useEffect(() => {
    if (!source || !scan || verified) return;
    const stop = new AbortController(),
      signal = AbortSignal.any([stop.signal, sessionSignal]);
    void (async () => {
      let next = performance.now() + 150;
      try {
        const pages = await source.book.annotatedPages(signal, {
          progress(checked, total) {
            if (!signal.aborted && performance.now() >= next) {
              setScanProgress(`Checking annotations · ${checked} of ${total}`);
              next = performance.now() + 200;
            }
          },
        });
        signal.throwIfAborted();
        setMarked({ source: source.book, pages, error: '' });
      } catch (error) {
        if (!signal.aborted) setMarked({ source: source.book, pages: [], error: errorText(error) });
      }
    })();
    return () => stop.abort();
  }, [source, scan, sessionSignal, verified]);
  const { mode, before, after, text } = options;
  const pages = useMemo(() => {
    if (!count) return PageSelection.empty;
    if (mode === 'annotated') return annotatedSelection(verified?.pages ?? [], count, before, after);
    return parsePages(mode === 'current' ? String(current) : mode === 'all' ? 'all' : (text ?? ''), count);
  }, [mode, before, after, text, current, count, verified]);
  const selection = typeof pages === 'string' ? null : pages;
  const rangeError = typeof pages === 'string' ? pages : '';

  const extension = useRef<{ anchor: number; base: PageSelection; add: boolean } | null>(null);
  function change(patch: Partial<Options>) {
    extension.current = null;
    if (patch.mode || patch.format) setScanProgress('');
    cached.current = null;
    setExported(false);
    setNotice('');
    setOptions((x) => ({
      ...x,
      review: x.review && patch.text === undefined && patch.mode === undefined,
      ...patch,
    }));
  }
  function selectPage(page: number, anchor?: number) {
    // Extending and shrinking a Shift selection should leave unrelated picks alone.
    const base = selection ?? PageSelection.empty;
    const gesture =
      anchor && extension.current?.anchor === anchor
        ? extension.current
        : { anchor: anchor ?? page, base, add: !base.has(page) };
    const next = gesture.base.setRange(page, gesture.anchor, gesture.add);
    change({ mode: 'range', text: next.toText() });
    if (anchor) extension.current = gesture;
  }

  async function start() {
    if (!doc || !displayed || running.current || (!whole && (!selection?.size || options.review))) return;
    const cancel = new AbortController();
    running.current = cancel;
    const signal = AbortSignal.any([sessionSignal, cancel.signal]);
    setBusy(true);
    try {
      await requireCurrent();
      signal.throwIfAborted();
      const stem = fileStem(displayed.title);
      // ZIP members include the document title. Single files can reuse
      // their bytes and keep the page suffix generated by exportDocument.
      if (cached.current && cached.current.stem !== stem && cached.current.filename.endsWith('.zip'))
        cached.current = null;
      if (!cached.current) {
        setNotice('Preparing export…');
        const prepared = await exportDocument(
          snapshot,
          { ...doc, title: displayed.title },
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
        cached.current = { ...prepared, stem };
      }
      const result = cached.current;
      const filename = stem + result.filename.slice(result.stem.length);
      const outcome = await exportFile(result.blob, filename, signal, requireCurrent);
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
  return {
    doc: displayed,
    source,
    options,
    current,
    change,
    selectPage,
    count,
    whole,
    scan,
    scanProgress,
    verified,
    retryScan: () => {
      setScanProgress('');
      setMarked(null);
    },
    selection,
    rangeError,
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
