import { useEffect, useMemo, useRef, useState } from 'react';
import { ChangeDialog, type Edit } from './ChangeDialog';
import type { MouseEvent } from 'react';
import { Icon } from '../components/Icon';
import { saveDownload } from './download';
import type { Download, DownloadFormat, Library, LibraryDocument, LibraryChange } from './types';
import type { Route } from '../app/useRoute';

type FolderPath = Pick<Route, 'section' | 'folder'> & { docs: Library['docs'] };
type Sort = { field: 'name' | 'date'; ascending: boolean };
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
const types = {
  folder: ['Folder', 'folder'],
  notebook: ['Notebook', 'notebook'],
  pdf: ['PDF', 'file-text'],
  epub: ['EPUB', 'book-open'],
} as const;
const collator = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' });
const dateFormat = new Intl.DateTimeFormat(undefined, { month: 'short', day: 'numeric', year: 'numeric' });
const pageSize = 40;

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
    <nav className='la-crumbs' aria-label='Folder path'>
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

type RowActions = {
  onEdit: (edit: Edit) => void;
  onChange: (change: LibraryChange) => void;
  onExport: (doc: LibraryDocument) => void;
};
function FileRow({
  doc,
  showLocation,
  download,
  onEdit,
  onChange,
  onExport,
}: RowActions & { doc: LibraryDocument; showLocation: boolean; download: Download }) {
  const [type, icon] = types[doc.kind];
  const folder = doc.kind === 'folder';
  const href = folder ? '#' + (doc.trash ? 'trash' : 'files') + '/' + doc.id : '#doc/' + doc.id;
  function save(event: MouseEvent<HTMLButtonElement>, format: DownloadFormat) {
    const menu = event.currentTarget.closest('details');
    if (menu) menu.open = false;
    download(doc, format);
  }
  return (
    <tr data-upload-folder={folder && !doc.trash ? doc.id : undefined}>
      <td aria-labelledby={'name-' + doc.id}>
        <div className='la-row-name'>
          <span className='la-file-icon' title={type}>
            <Icon name={icon} size={17} />
            <span className='la-sr-only'>{type}</span>
          </span>
          <div className='la-name-location'>
            <div className='la-title-line'>
              <a id={'name-' + doc.id} href={href} title={doc.title}>
                {doc.title}
              </a>
              {doc.pinned && (
                <span className='la-pinned'>
                  <Icon name='star' size={12} />
                  <span className='la-sr-only'>Favorite</span>
                </span>
              )}
            </div>
            {showLocation && (
              <small>{[doc.trash ? 'Trash' : 'Library', doc.folder].filter(Boolean).join(' / ')}</small>
            )}
          </div>
        </div>
      </td>
      <td className='la-date'>{doc.modified ? dateFormat.format(doc.modified) : 'Unknown'}</td>
      <td className='la-row-tools'>
        <details className='row-menu'>
          <summary className='la-icon-button' aria-label={'Actions for ' + doc.title}>
            <Icon name='ellipsis' size={17} />
          </summary>
          <div
            className='row-options'
            onClick={(e) => {
              const menu = e.currentTarget.closest('details');
              if (menu) menu.open = false;
            }}
          >
            {!folder && (
              <button type='button' onClick={() => onExport(doc)}>
                Export…
              </button>
            )}
            {!folder && (
              <button type='button' onClick={(e) => save(e, false)}>
                Download .rmdoc
              </button>
            )}
            {doc.kind === 'pdf' && (
              <button type='button' onClick={(e) => save(e, true)}>
                Original PDF
              </button>
            )}
            {doc.kind === 'epub' && (
              <button type='button' onClick={(e) => save(e, 'epub')}>
                Original EPUB
              </button>
            )}
            {doc.trash ? (
              <button type='button' onClick={() => onEdit({ action: 'restore', doc })}>
                Restore…
              </button>
            ) : (
              <>
                <button
                  type='button'
                  onClick={() => onChange({ action: 'favorite', document: doc.id, favorite: !doc.pinned })}
                >
                  {doc.pinned ? 'Remove from Favorites' : 'Add to Favorites'}
                </button>
                <button type='button' onClick={() => onEdit({ action: 'rename', doc })}>
                  Rename…
                </button>
                <button type='button' onClick={() => onEdit({ action: 'move', doc })}>
                  Move…
                </button>
                <button type='button' onClick={() => onEdit({ action: 'trash', doc })}>
                  Move to Trash…
                </button>
              </>
            )}
          </div>
        </details>
      </td>
    </tr>
  );
}

type CollectionProps = FolderPath &
  Pick<WorkspaceProps, 'refresh' | 'refreshing' | 'download'> &
  RowActions & { onUpload: () => void; busy: boolean; sort: Sort; setSort: (value: Sort) => void };

function Collection({
  docs,
  section,
  folder,
  sort,
  setSort,
  refresh,
  refreshing,
  download,
  onEdit,
  onChange,
  onExport,
  onUpload,
  busy,
}: CollectionProps) {
  const [search, setSearch] = useState('');
  const [type, setType] = useState('');
  const [page, setPage] = useState(0);
  const query = search.trim().toLocaleLowerCase();
  const selected = useMemo(() => {
    const inTrash = section === 'trash';
    const rows = Array.from(docs.values()).filter((doc) => {
      if (doc.trash !== inTrash || (type && doc.kind !== type) || (section === 'favorites' && !doc.pinned))
        return false;
      if (query && !(doc.title + ' ' + doc.folder).toLocaleLowerCase().includes(query)) return false;
      if (section === 'favorites') return true;
      if (folder) return doc.parent === folder;
      if (query && section === 'files') return true;
      const parent = docs.get(doc.parent);
      return !parent || parent.trash !== inTrash || parent.kind !== 'folder';
    });
    return rows.sort((a, b) => {
      if ((a.kind === 'folder') !== (b.kind === 'folder')) return a.kind === 'folder' ? -1 : 1;
      const names = collator.compare(a.title, b.title);
      const order = sort.field === 'name' ? names : (a.modified || 0) - (b.modified || 0);
      return (sort.ascending ? order : -order) || names;
    });
  }, [docs, section, folder, type, query, sort]);

  const last = Math.max(0, Math.ceil(selected.length / pageSize) - 1);
  const currentPage = Math.min(page, last);
  const start = currentPage * pageSize;
  const empty =
    query || type
      ? 'No matching files.'
      : section === 'favorites'
        ? 'No favorites.'
        : section === 'trash'
          ? 'Trash is empty.'
          : 'This folder is empty.';

  function sortHeader(field: Sort['field'], title: string) {
    const current = sort.field === field;
    return (
      <th
        scope='col'
        className={field === 'date' ? 'la-date' : undefined}
        aria-sort={current ? (sort.ascending ? 'ascending' : 'descending') : undefined}
      >
        <button
          type='button'
          className='la-sort'
          onClick={() => {
            setPage(0);
            setSort({ field, ascending: current ? !sort.ascending : field === 'name' });
          }}
        >
          {title}{' '}
          <Icon name={current ? (sort.ascending ? 'arrow-up' : 'arrow-down') : 'arrow-up-down'} size={13} />
        </button>
      </th>
    );
  }
  return (
    <section className='la-collection' aria-label='File list'>
      <div className='la-controls'>
        <label className='la-search'>
          <Icon name='search' size={16} />
          <input
            type='search'
            aria-label='Search files'
            placeholder='Search files'
            value={search}
            onChange={(e) => {
              setPage(0);
              setSearch(e.target.value);
            }}
          />
        </label>
        <label className='la-type-filter'>
          <Icon name='list-filter' size={15} />
          <select
            aria-label='Filter by type'
            value={type}
            onChange={(e) => {
              setPage(0);
              setType(e.target.value);
            }}
          >
            <option value=''>All types</option>
            {Object.entries(types).map(([value, [label]]) => (
              <option key={value} value={value}>
                {label}
              </option>
            ))}
          </select>
        </label>
        <div className='la-heading-actions'>
          {section === 'files' && (
            <>
              <button className='workspace-button' disabled={busy} onClick={onUpload}>
                Upload
              </button>
              <button
                className='workspace-button'
                disabled={busy}
                onClick={() => onEdit({ action: 'folder' })}
              >
                New folder
              </button>
            </>
          )}
          <button className='workspace-button' type='button' disabled={refreshing} onClick={() => refresh()}>
            <Icon name='refresh-cw' size={15} />
            Refresh
          </button>
        </div>
      </div>
      {selected.length ? (
        <table className='la-table'>
          <thead>
            <tr>
              {sortHeader('name', 'Name')}
              {sortHeader('date', 'Modified')}
              <th scope='col'>
                <span className='la-sr-only'>Actions</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {selected.slice(start, start + pageSize).map((doc) => (
              <FileRow
                key={doc.id}
                doc={doc}
                download={download}
                onEdit={onEdit}
                onChange={onChange}
                onExport={onExport}
                showLocation={!!query || section === 'favorites'}
              />
            ))}
          </tbody>
        </table>
      ) : (
        <p className='la-empty'>{empty}</p>
      )}
      {last > 0 && (
        <nav className='la-pagination' aria-label='File pages'>
          <span>
            {start + 1} to {Math.min(start + pageSize, selected.length)} of {selected.length}
          </span>
          <button
            className='workspace-button'
            disabled={!currentPage}
            onClick={() => setPage(currentPage - 1)}
          >
            Previous
          </button>
          <button
            className='workspace-button'
            disabled={currentPage === last}
            onClick={() => setPage(currentPage + 1)}
          >
            Next
          </button>
        </nav>
      )}
    </section>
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
        setNotice(sent === 1 ? 'Saved to library.' : sent + ' changes saved.');
      }
    } catch (e) {
      if (!signal.aborted)
        setNotice(
          (sent ? sent + ' already saved. ' : '') +
            (stop.signal.aborted
              ? 'Canceled.'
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
      className='workspace-page archive-library'
      aria-label='Document library'
    >
      <div
        onDragOver={(e) => {
          if (section === 'files' && e.dataTransfer.types.includes('Files')) e.preventDefault();
        }}
        onDrop={(e) => {
          if (section !== 'files') return;
          const files = Array.from(e.dataTransfer.files);
          if (!files.length) return;
          e.preventDefault();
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
        <h1 className={'workspace-title' + (!folder && section === 'files' ? ' la-sr-only' : '')}>{title}</h1>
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
          <div key={issue.id} className='library-change-status'>
            <span>
              {issue.name} · {issue.message}
            </span>
            {issue.original && (
              <button
                type='button'
                className='workspace-button'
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
              </button>
            )}
            {issue.dismissible && (
              <button
                type='button'
                className='workspace-button'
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
              </button>
            )}
          </div>
        ))}
        {notice && (
          <div className='library-change-status'>
            <output>{notice}</output>
            {busy && (
              <button className='workspace-button' onClick={() => active.current?.abort()}>
                Cancel
              </button>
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
          onClose={() => setEdit(null)}
        />
      )}
    </section>
  );
}
