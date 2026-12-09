import { useEffect, useState } from 'react';

import { DocumentPanelHeader } from '@/components/DocumentPanelHeader';
import { Button } from '@/components/ui/button';

import type { Library } from '../library/types';

import PDFTools from './PDFTools';
import { toolsSession, type ToolsSession, type Notebook } from './sources';

import '../export/export.css';

type Props = {
  library: Library;
  id: string;
  page: number;
  files: File[];
  collection: boolean;
  signal: AbortSignal;
  requireCurrent: () => Promise<void>;
  close: () => void;
  standard: () => void;
};

export default function ToolsView({
  library,
  id,
  page,
  files,
  collection,
  signal,
  requireCurrent,
  close,
  standard,
}: Props) {
  const [source, setSource] = useState<{ session: ToolsSession; doc: Notebook } | null>(null);
  const [error, setError] = useState('');
  // The draft refers to immutable signed input. Keep it pinned until the editor closes.
  const [snapshot] = useState(library);
  useEffect(() => {
    const stop = new AbortController();
    const lifetime = AbortSignal.any([signal, stop.signal]);
    const session = toolsSession(snapshot, lifetime, requireCurrent);
    void session
      .open(id)
      .then((doc) => {
        if (!lifetime.aborted) setSource({ session, doc });
      })
      .catch((err) => {
        if (!lifetime.aborted) setError(err instanceof Error ? err.message : 'Could not open PDF tools.');
      });
    return () => stop.abort();
  }, [snapshot, id, signal, requireCurrent]);
  return (
    <section className='tools-view rd-export' aria-label='PDF tools'>
      <DocumentPanelHeader title='PDF tools' documentName={snapshot.docs.get(id)?.title} onBack={close}>
        <Button variant='outline' type='button' onClick={standard}>
          Standard export
        </Button>
      </DocumentPanelHeader>
      {error ? (
        <p className='tools-notice' role='alert'>
          {error}
        </p>
      ) : source ? (
        <PDFTools {...source} current={page} initialFiles={files} startWithCollection={collection} />
      ) : (
        <output className='tools-notice'>Opening pages…</output>
      )}
    </section>
  );
}
