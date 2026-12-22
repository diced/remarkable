import { useLayoutEffect, useMemo, useRef, useState } from 'react';

import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import type { Library, LibraryDocument } from '../library/types';
import type { ReaderSession } from './useReaderSession';
import { canSharePages, maxPages, type Approval, type ChatGPTConnection, type PageChoice } from './chatGPT';

const selectStyle = 'min-w-0 rounded-md border border-input bg-card p-2 text-sm';
const hintStyle = 'text-xs leading-relaxed text-muted-foreground';
const path = (doc: LibraryDocument) => [doc.folder, doc.title].filter(Boolean).join(' / ');

function SharedPages({
  library,
  docs,
  selections,
  setSelections,
}: {
  library: Library;
  docs: Library['docs'];
  selections: PageChoice[];
  setSelections: (value: PageChoice[]) => void;
}) {
  const [search, setSearch] = useState('');
  const choices = useMemo(() => {
    const paths = new Map<string, number>();
    const readable = Array.from(docs.values()).filter((doc) => canSharePages(library, doc));
    for (const doc of readable) paths.set(path(doc), (paths.get(path(doc)) ?? 0) + 1);
    return readable
      .map((doc) => ({
        doc,
        label:
          paths.get(path(doc)) === 1 ? path(doc) : path(doc) + ' · ' + doc.kind + ' · ' + doc.id.slice(0, 8),
      }))
      .sort((a, b) => a.label.localeCompare(b.label));
  }, [docs, library]);
  const query = search.trim().toLocaleLowerCase();
  const chosen = new Set(selections.map(({ doc }) => doc.id));
  const available = choices.filter(
    ({ doc, label }) => !chosen.has(doc.id) && label.toLocaleLowerCase().includes(query),
  );
  return (
    <div className='grid grid-cols-1 gap-2'>
      <h3 className='font-medium'>Pages for reading and summaries</h3>
      <p className={hintStyle}>
        Share images of selected pages, including handwriting, and each selected document’s page count. Use
        ranges like 1–3, 5 or type “all”. Up to {maxPages} pages and 16 MiB total.
      </p>
      {selections.map(({ doc, pages }) => (
        <div key={doc.id} className='grid grid-cols-[1fr_auto] items-center gap-2'>
          <label className='grid min-w-0 gap-1 text-xs wrap-anywhere'>
            {choices.find((item) => item.doc === doc)?.label ?? path(doc)}
            <Input
              className='h-8 text-sm'
              aria-label={'Pages of ' + path(doc)}
              value={pages}
              maxLength={512}
              placeholder='1–3, 5 or all'
              onChange={(event) =>
                setSelections(
                  selections.map((row) => (row.doc.id === doc.id ? { doc, pages: event.target.value } : row)),
                )
              }
            />
          </label>
          <Button
            className='self-end'
            variant='ghost'
            aria-label={'Remove ' + path(doc)}
            onClick={() => setSelections(selections.filter((row) => row.doc.id !== doc.id))}
          >
            Remove
          </Button>
        </div>
      ))}
      {!choices.length ? (
        <p className={hintStyle}>No synced documents with readable pages.</p>
      ) : (
        selections.length < maxPages && (
          <>
            {choices.length > 12 && (
              <Input
                type='search'
                className='h-8 text-sm'
                value={search}
                onChange={(event) => setSearch(event.target.value)}
                placeholder='Find by title or folder'
                aria-label='Find a document'
              />
            )}
            <select
              aria-label='Add document pages'
              className={selectStyle}
              disabled={!available.length}
              value=''
              onChange={(event) => {
                const doc = docs.get(event.target.value);
                if (doc) setSelections([...selections, { doc, pages: '1' }]);
                setSearch('');
              }}
            >
              <option disabled value=''>
                {available.length ? 'Add document pages…' : 'No more matching documents'}
              </option>
              {available.map(({ doc, label }) => (
                <option key={doc.id} value={doc.id}>
                  {label}
                </option>
              ))}
            </select>
          </>
        )
      )}
    </div>
  );
}

type Props = { session: ReaderSession; library: Library } & (
  | { connection: ChatGPTConnection; onClose: () => void }
  | { connection?: undefined; onClose?: undefined }
);
export default function ChatGPTSharing({ session, library, connection, onClose }: Props) {
  const dialog = useRef<HTMLDialogElement>(null);
  const job = useRef<AbortController | null>(null);
  const [mode, setMode] = useState<Approval['mode']>('create');
  const [days, setDays] = useState<Approval['days']>(30);
  const [selections, setSelections] = useState<PageChoice[]>([]);
  const [progress, setProgress] = useState('');
  const [sending, setSending] = useState(false);
  const [error, setError] = useState('');
  const [done, setDone] = useState('');
  const sharing = connection ? 'connection' in connection : mode !== 'create';
  const { chatGPTDocuments } = session;
  const docs = useMemo(
    () => (sharing ? chatGPTDocuments(library) : null),
    [sharing, library, chatGPTDocuments],
  );
  const changed = selections.some(({ doc }) => docs?.get(doc.id) !== doc);
  const busy = session.busy || Boolean(progress);
  useLayoutEffect(() => {
    const modal = dialog.current;
    modal?.showModal();
    return () => {
      job.current?.abort();
      modal?.close();
    };
  }, []);
  function close() {
    if (sending) return;
    job.current?.abort();
    if (onClose) onClose();
    else location.replace(new URL('.', location.href));
  }
  async function save(disconnect = false) {
    if (job.current || busy) return;
    if (disconnect && !window.confirm('Disconnect ChatGPT and stop access to this library?')) return;
    const task = new AbortController();
    job.current = task;
    setSending(disconnect);
    setProgress(disconnect ? 'Disconnecting…' : 'Preparing…');
    setError('');
    try {
      if (disconnect) {
        await session.chatGPTConnection('DELETE');
        setDone('ChatGPT disconnected.');
      } else {
        if (connection && !('connection' in connection)) return;
        await session.saveChatGPT(
          {
            library,
            grant: connection ?? { mode, days },
            selections,
            progress: (message, uploading) => {
              setProgress(message);
              setSending(Boolean(uploading));
            },
          },
          task.signal,
        );
        if (connection)
          setDone(
            selections.length
              ? 'Catalog and selected pages updated.'
              : 'Catalog updated. No pages are shared.',
          );
      }
    } catch (cause) {
      if (!task.signal.aborted)
        setError(cause instanceof Error ? cause.message : 'Could not save ChatGPT settings.');
    } finally {
      job.current = null;
      setSending(false);
      setProgress('');
    }
  }

  const settings = (
    <div className='grid grid-cols-1 gap-4 text-sm leading-relaxed'>
      <h1 className='text-2xl font-semibold tracking-tight' id='chatgpt-heading'>
        {connection ? 'Manage ChatGPT' : 'Connect ChatGPT?'}
      </h1>
      {done ? (
        <>
          <output>{done}</output>
          <Button className='justify-self-start' variant='outline' onClick={close}>
            Done
          </Button>
        </>
      ) : (
        <>
          <fieldset className='grid min-w-0 grid-cols-1 gap-3' disabled={busy}>
            {connection?.mode === 'pdf' ? (
              <p>
                ChatGPT can upload PDFs only. Reconnect from ChatGPT to choose new permissions and a duration.
              </p>
            ) : (
              <p>
                ChatGPT can add PDFs, EPUBs, text notes saved as EPUBs, and folders. This server sees uploads
                before encrypting them for sync. Update your tablet proxy before sending items.
              </p>
            )}
            {connection ? (
              <>
                {connection.expires !== undefined && (
                  <p className={hintStyle}>
                    {connection.expires
                      ? 'Access expires ' + new Date(connection.expires * 1000).toLocaleString()
                      : 'Access continues until you disconnect.'}
                  </p>
                )}
                {connection.mode === 'organize' && (
                  <p>ChatGPT can rename, move and favorite existing items.</p>
                )}
                {connection.mode === 'create' && (
                  <p>Reconnect from ChatGPT to allow library search and page sharing.</p>
                )}
              </>
            ) : (
              <>
                <label className='flex flex-wrap items-center justify-between gap-2'>
                  Access duration
                  <select
                    className={selectStyle}
                    value={days}
                    onChange={(event) => setDays(Number(event.target.value) as Approval['days'])}
                  >
                    {[30, 90, 365].map((count) => (
                      <option key={count} value={count}>
                        {count} days
                      </option>
                    ))}
                    <option value={0}>Until disconnected</option>
                  </select>
                </label>
                <label className='flex items-start gap-2 border-t border-border pt-3'>
                  <input
                    type='checkbox'
                    className='mt-1 size-4 shrink-0'
                    checked={sharing}
                    onChange={(event) => {
                      setMode(event.target.checked ? 'catalog' : 'create');
                      setSelections([]);
                    }}
                  />
                  Allow ChatGPT to search my library and read pages I select
                </label>
                <label className='flex items-start gap-2 has-disabled:text-muted-foreground'>
                  <input
                    className='mt-1 size-4 shrink-0'
                    type='checkbox'
                    disabled={!sharing}
                    checked={mode === 'organize'}
                    onChange={(event) => setMode(event.target.checked ? 'organize' : 'catalog')}
                  />
                  Allow ChatGPT to rename, move and favorite existing items
                </label>
              </>
            )}
            {docs ? (
              <>
                <p className={hintStyle}>
                  Sharing gives this server and ChatGPT the titles, folders, IDs, types, favorites and
                  modification dates of {docs.size.toLocaleString()} synced items, plus the pages you choose.
                  It excludes Trash and pending changes. The shared copy works while the tablet sleeps and
                  only updates when you share again.
                </p>
                {connection && 'connection' in connection && (
                  <p className='text-xs'>
                    {connection.updated
                      ? 'Last shared ' + new Date(connection.updated).toLocaleString() + '. '
                      : ''}
                    Updating replaces all previously shared pages. Leave the list empty to clear them.
                  </p>
                )}
                <SharedPages
                  library={library}
                  docs={docs}
                  selections={selections}
                  setSelections={setSelections}
                />
              </>
            ) : (
              <p className={hintStyle}>
                Your existing library stays encrypted. ChatGPT cannot search it or read your pages.
              </p>
            )}
            {!connection && (
              <p className={hintStyle}>
                Continue only if you started this request in ChatGPT. Connecting replaces any earlier
                connection. Disconnect anytime in the account menu.
              </p>
            )}
          </fieldset>
          {progress && <output className='wrap-anywhere'>{progress}</output>}
          {(error || changed) && (
            <p role='alert' className='text-destructive wrap-anywhere'>
              {changed ? 'The library changed. Remove and reselect affected documents.' : error}
            </p>
          )}
          <div className='flex flex-wrap gap-2'>
            {(!connection || sharing) && (
              <Button disabled={busy || changed} onClick={() => save()}>
                {!connection
                  ? 'Connect ChatGPT'
                  : selections.length
                    ? 'Update catalog and pages'
                    : 'Update catalog and clear pages'}
              </Button>
            )}
            <Button variant='outline' onClick={close} disabled={sending}>
              {connection ? 'Close' : 'Cancel'}
            </Button>
            {connection && (
              <Button variant='ghost' disabled={busy} onClick={() => save(true)}>
                Disconnect ChatGPT
              </Button>
            )}
          </div>
        </>
      )}
    </div>
  );
  return connection ? (
    <dialog
      ref={dialog}
      aria-labelledby='chatgpt-heading'
      className='fixed inset-0 m-auto max-h-[90dvh] w-[min(32rem,94vw)] overflow-y-auto rounded-lg border border-border bg-card p-5 text-foreground backdrop:bg-black/35'
      onCancel={(event) => {
        event.preventDefault();
        close();
      }}
    >
      {settings}
    </dialog>
  ) : (
    <section className='mx-auto my-6 max-w-[32rem] px-(--page-gutter)'>{settings}</section>
  );
}
