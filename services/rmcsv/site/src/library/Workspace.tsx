import { useEffect, useRef, useState } from 'react';

import { Button } from '@/components/ui/button';

import { Icon } from '../components/Icon';
import type { Route } from '../app/useRoute';

import { ChangeDialog, type Edit } from './ChangeDialog';
import { Collection, type Sort } from './Collection';
import { saveDownload } from './download';
import type { Download, Library, LibraryDocument, LibraryChange } from './types';

type FolderPath = Pick<Route, 'section' | 'folder'> & { docs: Library['docs'] };
type WorkspaceProps = {
  library: Library;
  route: Route;
  refresh: () => void;
  refreshing?: boolean;
  download: Download;
  signal: AbortSignal;
  onExport: (doc: LibraryDocument) => void;
};

const titles = { files: 'Library', favorites: 'Favorites', trash: 'Trash' };
function Breadcrumbs({ docs, folder, section }: FolderPath) {
  if (!folder) return null;
  const parents = [];
  const current = docs.get(folder);
  let parent = current && docs.get(current.parent);
  while (parent && parent.trash === (section === 'trash')) {
    parents.unshift(parent);
    parent = docs.get(parent.parent);
  }
  return (
    <nav
      className='mb-2 flex min-w-0 flex-wrap items-center gap-1.5 text-xs text-muted-foreground [&_a:hover]:underline [&_span]:inline-flex [&_span]:items-center'
      aria-label='Folder path'
    >
      <a href={'#' + section}>{titles[section]}</a>
      {parents.map((p) => (
        <span key={p.id}>
          <Icon name='chevron-right' size={12} />
          <a href={'#' + section + '/' + p.id}>{p.title}</a>
        </span>
      ))}
    </nav>
  );
}

export function Workspace({
  library,
  route,
  refresh,
  refreshing,
  download,
  signal,
  onExport,
}: WorkspaceProps) {
  const [sort, setSort] = useState<Sort>({ field: 'name', ascending: true });
  const { folder, section, doc } = route;
  const [edit, setEdit] = useState<Edit | null>(null),
    [notice, setNotice] = useState(''),
    [busy, setBusy] = useState(false);
  const active = useRef<AbortController | null>(null),
    input = useRef<HTMLInputElement>(null);
  useEffect(() => () => active.current?.abort(), [signal]);
  async function send(batch: { change: LibraryChange; file?: Blob }[]) {
    if (!batch.length || active.current || signal.aborted) return;
    const stop = new AbortController();
    active.current = stop;
    setBusy(true);
    const life = AbortSignal.any([signal, stop.signal]);
    let sent = 0;
    try {
      for (const { change, file } of batch) {
        setNotice(file ? 'Uploading file ' + (sent + 1) + ' of ' + batch.length + '…' : 'Saving…');
        await library.submitChange(change, file, life);
        sent++;
      }
      if (!life.aborted) {
        setEdit(null);
        setNotice(sent === 1 ? 'Sent for sync.' : `${sent} changes sent for sync.`);
      }
    } catch (e) {
      if (!signal.aborted)
        setNotice(
          (sent ? `Sent ${sent} of ${batch.length} changes for sync. ` : '') +
            (stop.signal.aborted
              ? 'Stopped. Refresh to check whether the last change arrived.'
              : e instanceof Error
                ? e.message
                : 'Could not send this change.'),
        );
    } finally {
      if (active.current === stop) {
        active.current = null;
        if (!signal.aborted) setBusy(false);
      }
    }
  }
  function upload(files: File[], parent: string) {
    if (!files.length) return;
    const batch: { change: LibraryChange; file: File }[] = [];
    for (const file of files) {
      const format = file.name.split('.').at(-1)?.toLowerCase();
      if (
        (format !== 'pdf' && format !== 'epub' && format !== 'rmdoc') ||
        !file.size ||
        file.size > 64 << 20
      ) {
        setNotice('Choose PDF, EPUB, or .rmdoc files up to 64 MiB each.');
        return;
      }
      batch.push({
        file,
        change: {
          action: 'upload',
          format,
          parent,
          name: file.name.slice(0, -format.length - 1) || 'Document',
        },
      });
    }
    void send(batch);
  }
  const title = library.docs.get(folder)?.title || titles[section];
  useEffect(() => {
    if (!doc) document.title = title + ' · rmcsv';
  }, [title, doc]);

  return (
    <section
      id='workspace'
      hidden={!!doc}
      className='w-full min-w-0 px-(--page-gutter) pt-5 pb-6 font-mono'
      aria-label='Document library'
    >
      <div
        onDragOver={(e) => {
          if (!e.dataTransfer.types.includes('Files')) return;
          e.preventDefault();
          e.dataTransfer.dropEffect = section === 'files' && !busy ? 'copy' : 'none';
        }}
        onDrop={(e) => {
          const files = Array.from(e.dataTransfer.files);
          if (!files.length) return;
          e.preventDefault();
          if (section !== 'files' || busy) return;
          const target =
            e.target instanceof Element ? e.target.closest<HTMLElement>('[data-upload-folder]') : null;
          upload(files, target?.dataset.uploadFolder ?? folder);
        }}
      >
        <input
          ref={input}
          hidden
          type='file'
          multiple
          accept='.pdf,.epub,.rmdoc'
          aria-label='Choose library files'
          onChange={(e) => {
            upload(Array.from(e.target.files ?? []), folder);
            e.target.value = '';
          }}
        />
        <Breadcrumbs docs={library.docs} section={section} folder={folder} />
        <h1
          className={
            'mb-2 text-xl font-semibold tracking-tight' + (!folder && section === 'files' ? ' sr-only' : '')
          }
        >
          {title}
        </h1>
        <Collection
          key={section + '/' + folder}
          docs={library.docs}
          folder={folder}
          section={section}
          sort={sort}
          setSort={setSort}
          refresh={refresh}
          refreshing={refreshing}
          download={download}
          onExport={onExport}
          busy={busy}
          onUpload={() => input.current?.click()}
          onEdit={(value) => {
            if (!busy) {
              setNotice('');
              setEdit(value);
            }
          }}
          onChange={(change) => {
            void send([{ change }]);
          }}
        />
        {library.issues.map((issue) => (
          <div key={issue.id} className='mt-4 flex items-center gap-2 text-sm text-muted-foreground'>
            <span>
              {issue.name} · {issue.message}
            </span>
            {issue.original && (
              <Button
                variant='outline'
                type='button'
                onClick={async () => {
                  try {
                    const original = issue.original!;
                    const file = await original.read(signal);
                    signal.throwIfAborted();
                    saveDownload(file, original.filename);
                  } catch (e) {
                    if (!signal.aborted) setNotice(e instanceof Error ? e.message : 'Download failed.');
                  }
                }}
              >
                Download original
              </Button>
            )}
            {issue.dismissible && (
              <Button
                variant='outline'
                type='button'
                onClick={async () => {
                  try {
                    await library.dismissIssue(issue.id, signal);
                  } catch (e) {
                    if (!signal.aborted)
                      setNotice(e instanceof Error ? e.message : 'Could not dismiss the conflict.');
                  }
                }}
              >
                Dismiss
              </Button>
            )}
          </div>
        ))}
        {notice && (
          <div className='mt-4 flex items-center gap-2 text-sm text-muted-foreground'>
            <output>{notice}</output>
            {busy && (
              <Button variant='outline' onClick={() => active.current?.abort()}>
                Cancel
              </Button>
            )}
          </div>
        )}
      </div>
      {edit && (
        <ChangeDialog
          edit={edit}
          docs={library.docs}
          parent={folder}
          busy={busy}
          notice={notice}
          onSubmit={(change) => {
            void send([{ change }]);
          }}
          onClose={() => {
            active.current?.abort();
            setEdit(null);
          }}
        />
      )}
    </section>
  );
}
