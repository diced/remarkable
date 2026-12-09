import { useState, useRef, useEffect } from 'react';

import type { Notebook, ToolsSession } from './sources';
import { readCollection, resolveCollectedPage } from './pageCollection';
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
    () => new Map<string, Source>([[remoteKey(doc), { name: doc.name, doc }]]),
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
    const keep = new Set([...nextPages, ...undoPages].map((p) => p.source));
    const next = new Map(sources);
    for (const [id, source] of sources) {
      if (keep.has(id)) continue;
      next.delete(id);
      if ('pdf' in source) {
        previewQueue.forgetSource(id);
        source.pdf.dispose();
        locals.current.delete(source.pdf);
      } else if (source.doc !== doc) {
        previewQueue.forgetSource(id);
        session.release(source.doc.id);
      }
    }
    if (next.size !== sources.size) setSources(next);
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
      const collection = readCollection(session.library);
      if (!collection.length) {
        setStatus('No collected pages.');
        return;
      }
      setStatus('Opening collected pages');
      const added = new Map<string, Source>();
      const documents = new Map<string, Notebook | null>();
      const add: Page[] = [];
      const missing: string[] = [];
      for (const entry of collection) {
        let book = documents.get(entry.id);
        if (book === undefined) {
          const item = session.library.docs.get(entry.id);
          book = item && !item.trash && item.kind !== 'folder' ? await session.open(entry.id) : null;
          signal.throwIfAborted();
          documents.set(entry.id, book);
        }
        const number = book && resolveCollectedPage(entry, book);
        if (!number || !book) {
          missing.push(entry.name + ' p. ' + entry.page);
          continue;
        }
        const source = remoteKey(book);
        added.set(source, { name: book.name, doc: book });
        add.push({ key: allocateKey(), source, page: number });
      }
      if (add.length && !insert(add)) return;
      setSources((current) => new Map([...current, ...added]));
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
