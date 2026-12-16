import { useState, useRef, useEffect } from 'react';

import type { Notebook, ToolsSession } from './sources';
import { resolveCollectedPage } from './pageCollection';
import { LocalPreviews } from './LocalPDFPreview';
import { openLocalPDF, type LocalPDF } from './pdfToolsEngine';
import { remoteKey, maxPages, type Source, type Page } from './editorModel';

type Props = {
  doc: Notebook;
  session: ToolsSession;
  pageCount: number;
  allocateKey: () => number;
  insert: (pages: Page[]) => boolean;
  run: (action: (signal: AbortSignal) => Promise<void>) => void;
  setStatus: (message: string) => void;
};
export function useEditorSources({ doc, session, pageCount, allocateKey, insert, run, setStatus }: Props) {
  const [sources, setSources] = useState(
    () => new Map<string, Source>([[remoteKey(doc.id), { name: doc.name, doc }]]),
  );
  const [previewQueue] = useState(() => new LocalPreviews());
  const locals = useRef(new Set<LocalPDF>());
  useEffect(
    () => () => {
      previewQueue.clear();
      for (const pdf of locals.current) pdf.dispose();
      locals.current.clear();
    },
    [previewQueue],
  );
  function pruneSources(nextPages: Page[], undoPages: Page[]) {
    if (sources.size === 1) return;
    const keep = new Set([remoteKey(doc.id)]);
    for (const page of nextPages) keep.add(page.source);
    for (const page of undoPages) keep.add(page.source);
    const next = new Map(sources);
    for (const [id, source] of sources) {
      if (keep.has(id)) continue;
      next.delete(id);
      previewQueue.forgetSource(id);
      if ('pdf' in source) {
        source.pdf.dispose();
        locals.current.delete(source.pdf);
      } else source.doc.book.close();
    }
    if (next.size === sources.size) return;
    setSources(next);
    return keep;
  }
  function addFiles(files: File[]) {
    if (!files.length) return;
    run(async (signal) => {
      const added = new Map<string, Source>();
      const add: Page[] = [];
      const opened: LocalPDF[] = [];
      try {
        for (const file of files) {
          setStatus('Opening ' + file.name);
          if (!file.size) throw new Error(file.name + ' is empty.');
          const pdf = await openLocalPDF(file, signal);
          opened.push(pdf);
          signal.throwIfAborted();
          if (pageCount + add.length + pdf.count > maxPages)
            throw new Error('Choose fewer pages. The library limit is 20,000.');
          const key = 'file/' + allocateKey();
          added.set(key, { file, pdf, name: file.name });
          for (let n = 1; n <= pdf.count; n++) add.push({ key: allocateKey(), source: key, page: n });
        }
        if (!add.length) throw new Error('No pages found in these PDFs.');
        if (insert(add)) {
          setSources((current) => new Map([...current, ...added]));
          for (const pdf of opened) locals.current.add(pdf);
          opened.length = 0;
        }
      } finally {
        for (const pdf of opened) pdf.dispose();
      }
    });
  }
  function addCollection() {
    run(async (signal) => {
      const collection = session.library.collection.read();
      if (!collection.length) {
        setStatus('No collected pages.');
        return;
      }
      setStatus('Opening collected pages');
      const added = new Map<string, Source>();
      const opened = new Map<string, Notebook>();
      const add: Page[] = [];
      const missing: string[] = [];
      try {
        for (const entry of collection) {
          const key = remoteKey(entry.id);
          const existing = sources.get(key);
          let book = existing && 'doc' in existing ? existing.doc : opened.get(key);
          if (!book) {
            const item = session.library.docs.get(entry.id);
            if (item && !item.trash && item.kind !== 'folder') {
              book = await session.open(entry.id, signal);
              opened.set(key, book);
              signal.throwIfAborted();
            }
          }
          const number = book && resolveCollectedPage(entry, book);
          if (!number || !book) {
            missing.push(
              (session.library.docs.get(entry.id)?.title ?? 'Unavailable document') + ' p. ' + entry.page,
            );
            continue;
          }
          if (!existing) added.set(key, { name: book.name, doc: book });
          add.push({ key: allocateKey(), source: key, page: number });
        }
        if (add.length && !insert(add)) return;
        if (added.size) {
          setSources((current) => new Map([...current, ...added]));
          for (const key of added.keys()) opened.delete(key);
        }
      } finally {
        // A cancelled import or a removed page must not keep its PDF worker alive.
        for (const notebook of opened.values()) notebook.book.close();
      }
      setStatus(
        missing.length
          ? 'Unavailable: ' +
              missing.slice(0, 3).join(', ') +
              (missing.length > 3 ? ' and ' + (missing.length - 3) + ' more.' : '.')
          : '',
      );
    });
  }
  return { sources, previewQueue, pruneSources, addFiles, addCollection };
}
