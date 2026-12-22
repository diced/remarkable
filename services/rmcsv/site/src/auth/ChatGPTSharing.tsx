import { useLayoutEffect, useMemo, useRef, useState } from 'react';

import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import type { Library, LibraryDocument } from '../library/types';
import type { ReaderSession } from './useReaderSession';
import {
  canSharePages,
  maxPages,
  refreshPageChoices,
  type Approval,
  type ChatGPTConnection,
  type PageChoice,
} from './chatGPT';

const selectStyle =
  'min-w-0 rounded-md border border-input bg-card p-2 text-sm pointer-coarse:min-h-11 pointer-coarse:text-base';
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
  function changePages(doc: LibraryDocument, pages: string) {
    setSelections(selections.map((row) => (row.doc.id === doc.id ? { doc, pages } : row)));
  }
  return (
    <div className='grid grid-cols-1 gap-2'>
      <h3 className='font-medium'>Share pages for reading and summaries (optional)</h3>
      <p className={hintStyle}>
        Choose a document first, then enter page numbers or choose All pages. Sharing includes page images,
        handwriting and the document’s page count. Up to {maxPages} pages and 16 MiB total.
      </p>
      {!choices.length ? (
        <p className={hintStyle}>No synced documents with readable pages.</p>
      ) : (
        selections.length < Math.min(choices.length, maxPages) && (
          <>
            {choices.length > 12 && (
              <div className='grid gap-1'>
                <label htmlFor='chatgpt-search' className='text-xs'>
                  Filter documents by title or folder
                </label>
                <div className='flex gap-2'>
                  <Input
                    id='chatgpt-search'
                    type='search'
                    className='pointer-coarse:h-11'
                    value={search}
                    onChange={(event) => setSearch(event.target.value)}
                    placeholder='Search documents'
                    autoComplete='off'
                  />
                  {search && (
                    <Button variant='outline' onClick={() => setSearch('')}>
                      Clear search
                    </Button>
                  )}
                </div>
              </div>
            )}
            {available.length ? (
              <label className='grid min-w-0 gap-1 text-xs'>
                {selections.length ? 'Add another document' : 'Document'}
                <select
                  className={selectStyle}
                  value=''
                  onChange={(event) => {
                    const doc = docs.get(event.target.value);
                    if (doc) setSelections([{ doc, pages: '1' }, ...selections]);
                    setSearch('');
                  }}
                >
                  <option disabled value=''>
                    Choose a document…
                  </option>
                  {available.map(({ doc, label }) => (
                    <option key={doc.id} value={doc.id}>
                      {label}
                    </option>
                  ))}
                </select>
              </label>
            ) : (
              <output className={hintStyle}>
                No matching documents. Clear the search, choose a document, then choose All pages to share the
                entire document.
              </output>
            )}
          </>
        )
      )}
      {selections.map(({ doc, pages }) => (
        <div
          key={doc.id}
          className='grid grid-cols-[minmax(0,1fr)_auto] items-center gap-2 rounded-md border border-border p-2'
        >
          <span className='text-sm wrap-anywhere'>
            {choices.find((item) => item.doc === doc)?.label ?? path(doc)}
          </span>
          <Button
            variant='ghost'
            aria-label={'Remove ' + path(doc)}
            onClick={() => setSelections(selections.filter((row) => row.doc.id !== doc.id))}
          >
            Remove
          </Button>
          <label className='grid min-w-0 gap-1 text-xs' htmlFor={'pages-' + doc.id}>
            Pages
            <Input
              id={'pages-' + doc.id}
              className='pointer-coarse:h-11'
              aria-label={'Pages of ' + path(doc)}
              value={pages}
              maxLength={512}
              placeholder='1–3, 5 or all'
              autoCapitalize='off'
              autoComplete='off'
              onChange={(event) => changePages(doc, event.target.value)}
            />
          </label>
          <Button
            className='self-end'
            variant='outline'
            onClick={() => changePages(doc, 'all')}
            aria-label={'All pages of ' + path(doc)}
          >
            All pages
          </Button>
        </div>
      ))}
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
  const existing = connection && 'connection' in connection ? connection : null;
  const [all, setAll] = useState(existing?.all ?? false);
  const recheck = all && existing?.canRecheck;
  const [auto, setAuto] = useState(Boolean(existing?.auto && !existing.all));
  const [picked, setPicked] = useState<PageChoice[]>([]);
  const [progress, setProgress] = useState('');
  const [sending, setSending] = useState(false);
  const [error, setError] = useState('');
  const [done, setDone] = useState('');
  const sharing = connection ? 'connection' in connection : mode !== 'create';
  const { chatGPTDocuments } = session;
  const docs = useMemo(
    () => (sharing && !all ? chatGPTDocuments(library) : null),
    [sharing, all, library, chatGPTDocuments],
  );
  const selections = docs ? refreshPageChoices(docs, picked) : picked;
  const changed = !all && selections.some(({ doc }) => docs?.get(doc.id) !== doc);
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
            grant: { ...(connection ?? { mode, days }), all, auto: all || auto },
            selections: all ? [] : selections,
            progress: (message, uploading) => {
              setProgress(message);
              setSending(Boolean(uploading));
            },
          },
          task.signal,
        );
        if (connection)
          setDone(
            recheck
              ? 'Recheck requested. The last shared copy stays available until your tablet finishes.'
              : all
                ? 'All documents and pages will be available after your updated tablet syncs.'
                : selections.length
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
                      setAll(false);
                      setAuto(false);
                      setPicked([]);
                    }}
                  />
                  Allow ChatGPT to search my library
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
            {sharing ? (
              <>
                <fieldset className='grid min-w-0 gap-2 rounded-md border border-border px-3 py-2'>
                  <legend className='px-1 font-medium'>What can ChatGPT read?</legend>
                  <label className='flex items-start gap-2'>
                    <input
                      type='radio'
                      name='chatgpt-access'
                      value='all'
                      className='mt-1 size-4 shrink-0'
                      checked={all}
                      onChange={() => setAll(true)}
                    />
                    <span>
                      All documents and pages{' '}
                      <span className='text-xs text-muted-foreground'>(recommended)</span>
                    </span>
                  </label>
                  <label className='flex items-start gap-2'>
                    <input
                      type='radio'
                      name='chatgpt-access'
                      value='selected'
                      className='mt-1 size-4 shrink-0'
                      checked={!all}
                      onChange={() => setAll(false)}
                    />
                    Catalog and selected pages
                  </label>
                </fieldset>
                {existing?.preparing ? (
                  <output>Waiting for the tablet to finish the first sync. Keep it online.</output>
                ) : existing?.inventoryPending ? (
                  <output>Waiting for the tablet to recheck shared files. Keep it online.</output>
                ) : existing?.updated ? (
                  <p className={hintStyle}>Last shared {new Date(existing.updated).toLocaleString()}.</p>
                ) : null}
                {all ? (
                  <>
                    <p>
                      Your rmcsv server and ChatGPT can read all current and future synced documents and pages
                      outside Trash, including original files and handwriting. ChatGPT can search synced
                      recognition text and export shared pages as PDFs. Use a server you trust. Your vault
                      keys stay private.
                    </p>
                    <p className={hintStyle}>
                      {!existing?.all && 'Bring your updated tablet online once to prepare access. '}
                      Each sync refreshes the library automatically, even with your browser closed. The
                      60-page selection limit doesn’t apply.
                    </p>
                  </>
                ) : docs ? (
                  <>
                    <p className={hintStyle}>
                      Sharing gives this server and ChatGPT the titles, folders, IDs, types, favorites and
                      modification dates of {docs.size.toLocaleString()} synced items, plus the pages you
                      choose. ChatGPT can export those images as a PDF. It excludes Trash, pending changes and
                      the handwriting index. The shared copy works while the tablet sleeps.
                    </p>
                    <label className='flex items-start gap-2'>
                      <input
                        className='mt-1 size-4 shrink-0'
                        type='checkbox'
                        checked={auto}
                        aria-describedby='chatgpt-refresh-details'
                        onChange={(event) => setAuto(event.target.checked)}
                      />
                      Refresh automatically when my tablet syncs
                    </label>
                    <p id='chatgpt-refresh-details' className={hintStyle}>
                      {auto
                        ? 'Each sync shares future titles and other catalog details, even with your browser closed. Only selected pages update, tracked by page ID if they move. Tablet previews may have lower resolution. If a preview is unavailable, the previous image keeps its original date.'
                        : 'The catalog and selected pages only update when you share again.'}
                    </p>
                    {existing && (
                      <p className='text-xs'>
                        Updating replaces all previously shared pages. Reselect the pages you want to keep
                        before saving. Leave the list empty to clear them.
                      </p>
                    )}
                    <SharedPages
                      library={library}
                      docs={docs}
                      selections={selections}
                      setSelections={setPicked}
                    />
                  </>
                ) : null}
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
            {recheck && (
              <Button variant='outline' disabled={busy} onClick={() => save()}>
                Recheck shared files
              </Button>
            )}
            {(!connection || (sharing && !(existing?.all && all))) && (
              <Button disabled={busy || changed} onClick={() => save()}>
                {all
                  ? 'Share all documents and pages'
                  : !connection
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
