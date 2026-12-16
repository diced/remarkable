import { useEffect, useRef, useState } from 'react';

import { Button } from '@/components/ui/button';

import { Icon } from '../components/Icon';
import { sectionTitles, type Route } from '../app/useRoute';

import { ChangeDialog, type Edit } from './ChangeDialog';
import { Collection, savedSort, type Sort } from './Collection';
import { prepareUploads } from './changes';
import { exportMessages, useFileExport } from '../export/useFileExport';
import { fileStem } from './download';
import type { Library, LibraryDocument, LibraryChange, SyncIssue } from './types';

type FolderPath = Pick<Route, 'section' | 'folder'> & { docs: Library['docs'] };
type WorkspaceProps = {
  library: Library;
  route: Route;
  refresh: () => void;
  refreshing?: boolean;
  requireCurrent: () => Promise<void>;
  signal: AbortSignal;
  onExport: (doc: LibraryDocument) => void;
};

function uploadTarget(target: EventTarget | null) {
  return target instanceof Element
    ? target.closest<HTMLElement>('[data-upload-folder]')?.dataset.uploadFolder
    : undefined;
}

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
      className='mb-2 flex min-w-0 flex-wrap wrap-anywhere items-center gap-1.5 text-xs text-muted-foreground [&_a:hover]:underline [&_span]:inline-flex [&_span]:items-center'
      aria-label='Folder path'
    >
      <a href={'#' + section}>{sectionTitles[section]}</a>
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
  requireCurrent,
  signal,
  onExport,
}: WorkspaceProps) {
  const { exportFile, shareDialog } = useFileExport();
  const [sort, setSort] = useState<Sort>(savedSort);
  const { folder, section, doc } = route;
  const [dropFolder, setDropFolder] = useState<string>();
  const [edit, setEdit] = useState<Edit | null>(null),
    [notice, setNotice] = useState(''),
    [busy, setBusy] = useState(false);
  const active = useRef<AbortController | null>(null),
    input = useRef<HTMLInputElement>(null);
  useEffect(() => () => active.current?.abort(), [signal]);
  async function run(label: string, work: (life: AbortSignal) => Promise<string>) {
    if (active.current || signal.aborted) return;
    const stop = new AbortController();
    active.current = stop;
    setBusy(true);
    setNotice(label);
    try {
      const message = await work(AbortSignal.any([signal, stop.signal]));
      if (!signal.aborted) setNotice(message);
    } catch (error) {
      if (!signal.aborted)
        setNotice(stop.signal.aborted ? 'Canceled.' : error instanceof Error ? error.message : 'Try again.');
    } finally {
      active.current = null;
      if (!signal.aborted) setBusy(false);
    }
  }

  function send(selection: LibraryChange | File[], parent = folder) {
    const uploading = Array.isArray(selection);
    return run(uploading ? 'Checking files…' : 'Saving…', async (life) => {
      const batch = uploading
        ? await prepareUploads(selection, parent, library.remainingChanges, life)
        : [{ change: selection, file: undefined }];
      for (const [i, { change, file }] of batch.entries()) {
        life.throwIfAborted();
        if (file) {
          const count = batch.length > 1 ? `${i + 1} of ${batch.length} · ` : '';
          setNotice(`${count}Uploading “${file.name}”…`);
        }
        try {
          await library.submitChange(change, file, life);
        } catch (error) {
          const prefix = i ? `Sent ${i} of ${batch.length} changes for sync. ` : '';
          if (life.aborted) return prefix + 'Stopped. Refresh to check whether the last change arrived.';
          const detail = error instanceof Error ? error.message : 'Could not send this change.';
          return prefix + (file ? `Could not upload “${file.name}”. ` : '') + detail;
        }
      }
      setEdit(null);
      return batch.length === 1 ? 'Sent for sync.' : `${batch.length} changes sent for sync.`;
    });
  }

  function download(filename: string, read: (life: AbortSignal) => Promise<Blob>) {
    return run(`Preparing “${filename}”…`, async (life) => {
      await requireCurrent();
      life.throwIfAborted();
      const file = await read(life);
      return exportMessages[await exportFile(file, filename, life, requireCurrent)];
    });
  }

  function dismiss(issue: SyncIssue) {
    const prompt = issue.original
      ? `Discard “${issue.original.filename}” from the sync queue? Download the original first if you need a copy.`
      : `Remove the failed change for “${issue.name}” and any attached file from the sync queue?`;
    if (!window.confirm(prompt)) return;
    void run('Removing from queue…', async (life) => {
      await library.dismissIssue(issue.id, life);
      return 'Removed from the sync queue.';
    });
  }

  const title = library.docs.get(folder)?.title || sectionTitles[section];

  return (
    <section
      id='workspace'
      hidden={!!doc}
      className='w-full min-w-0 px-(--page-gutter) pt-5 pb-6 font-mono'
      aria-label='Document library'
    >
      <div
        className='min-h-[calc(100dvh-var(--mast-height)-3rem)]'
        onDragOver={(e) => {
          if (!e.dataTransfer.types.includes('Files')) return;
          e.preventDefault();
          const enabled = section === 'files' && !busy;
          e.dataTransfer.dropEffect = enabled ? 'copy' : 'none';
          setDropFolder(enabled ? uploadTarget(e.target) : undefined);
        }}
        onDragLeave={(e) => {
          if (!(e.relatedTarget instanceof Node) || !e.currentTarget.contains(e.relatedTarget))
            setDropFolder(undefined);
        }}
        onDrop={(e) => {
          setDropFolder(undefined);
          const files = Array.from(e.dataTransfer.files);
          if (!files.length) return;
          e.preventDefault();
          if (section !== 'files' || busy) return;
          void send(files, uploadTarget(e.target) ?? folder);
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
            if (e.target.files?.length) void send(Array.from(e.target.files));
            e.target.value = '';
          }}
        />
        <Breadcrumbs docs={library.docs} section={section} folder={folder} />
        <h1
          className={
            'mb-2 text-xl font-semibold tracking-tight wrap-anywhere' +
            (!folder && section === 'files' ? ' sr-only' : '')
          }
        >
          {title}
        </h1>
        {!edit && notice && (
          <div className='sticky top-0 z-10 mb-2 flex items-center gap-2 border-b bg-background py-1 text-sm text-muted-foreground'>
            <output className='min-w-0 flex-1 wrap-anywhere'>{notice}</output>
            <Button
              type='button'
              variant='ghost'
              size='sm'
              onClick={() => (busy ? active.current?.abort() : setNotice(''))}
            >
              {busy ? 'Cancel' : 'Dismiss'}
            </Button>
          </div>
        )}
        {library.issues.length > 0 && (
          <details className='mb-3 border-b pb-2 text-sm'>
            <summary className='cursor-pointer font-medium'>
              {library.issues.length === 1 ? '1 sync issue' : `${library.issues.length} sync issues`}
            </summary>
            {library.issues.map((issue) => {
              const { original } = issue;
              return (
                <div key={issue.id} className='mt-2 flex flex-wrap items-center gap-2'>
                  <span className='min-w-0 flex-1 basis-48 wrap-anywhere'>
                    {issue.name} · {issue.message}
                  </span>
                  {original && (
                    <Button
                      variant='outline'
                      type='button'
                      disabled={busy}
                      onClick={() => download(original.filename, original.read)}
                    >
                      Download original
                    </Button>
                  )}
                  {issue.dismissible && (
                    <Button variant='outline' type='button' disabled={busy} onClick={() => dismiss(issue)}>
                      {original ? 'Discard upload…' : 'Dismiss…'}
                    </Button>
                  )}
                </div>
              );
            })}
          </details>
        )}
        <Collection
          key={section + '/' + folder}
          docs={library.docs}
          folder={folder}
          opened={doc}
          dropFolder={dropFolder}
          section={section}
          sort={sort}
          setSort={setSort}
          refresh={refresh}
          refreshing={refreshing}
          download={(entry, format) =>
            download(fileStem(entry.title) + '.' + format, (life) => library.download(entry.id, format, life))
          }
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
            void send(change);
          }}
        />
      </div>
      {shareDialog}
      {edit && (
        <ChangeDialog
          edit={edit}
          docs={library.docs}
          parent={folder}
          busy={busy}
          notice={notice}
          onSubmit={(change) => {
            void send(change);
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
