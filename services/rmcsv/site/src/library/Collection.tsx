import { useMemo, useState } from 'react';

import { Table, TableHeader, TableBody, TableHead, TableRow } from '@/components/ui/table';
import { Button } from '@/components/ui/button';

import { Icon } from '../components/Icon';
import type { Route } from '../app/useRoute';

import { documentKinds } from './documentKinds';
import { FileRow, type RowActions } from './FileRow';
import type { Download, Library, LibraryDocument } from './types';

export type Sort = { field: 'name' | 'date'; ascending: boolean };
type FolderPath = Pick<Route, 'section' | 'folder'> & { docs: Library['docs'] };
const collator = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' });
const pageSize = 40;

function createCollectionSearch(rows: LibraryDocument[], sort: Sort) {
  const direction = sort.ascending ? 1 : -1;
  function compare(a: LibraryDocument, b: LibraryDocument) {
    if ((a.kind === 'folder') !== (b.kind === 'folder')) return a.kind === 'folder' ? -1 : 1;
    if (sort.field === 'date') {
      const dates = (a.modified || 0) - (b.modified || 0);
      if (dates) return dates * direction;
      return collator.compare(a.title, b.title);
    }
    return collator.compare(a.title, b.title) * direction;
  }

  const labels = new Map<LibraryDocument, string>();
  let sorted: { query: string; rows: LibraryDocument[] } | undefined;
  return (query: string) => {
    if (sorted?.query === query) return sorted.rows;
    function matches(doc: LibraryDocument) {
      let label = labels.get(doc);
      if (label === undefined) {
        label = (doc.title + ' ' + doc.folder).toLocaleLowerCase();
        labels.set(doc, label);
      }
      return label.includes(query);
    }

    // Narrowing a search preserves the order of its already-sorted matches.
    if (sorted && query.includes(sorted.query)) return sorted.rows.filter(matches);
    const selected = query ? rows.filter(matches) : rows.slice();
    sorted = { query, rows: selected.sort(compare) };
    return sorted.rows;
  };
}

type CollectionProps = FolderPath &
  RowActions & {
    onUpload: () => void;
    busy: boolean;
    sort: Sort;
    setSort: (value: Sort) => void;
    refresh: () => void;
    refreshing?: boolean;
    download: Download;
  };

export function Collection({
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
  const searching = query !== '';
  const includeNested = searching && section === 'files' && !folder;
  const rows = useMemo(() => {
    const inTrash = section === 'trash';
    return Array.from(docs.values()).filter((doc) => {
      if (doc.trash !== inTrash || (type && doc.kind !== type)) return false;
      if (section === 'favorites') return doc.pinned;
      if (folder) return doc.parent === folder;
      if (includeNested) return true;
      const parent = docs.get(doc.parent);
      return !parent || parent.trash !== inTrash || parent.kind !== 'folder';
    });
  }, [docs, section, folder, type, includeNested]);
  const searchRows = useMemo(() => createCollectionSearch(rows, sort), [rows, sort]);
  const selected = useMemo(() => searchRows(query), [searchRows, query]);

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
      <TableHead
        scope='col'
        className={
          field === 'date'
            ? 'w-[7.3rem] max-[380px]:w-[5.7rem] text-xs text-muted-foreground sm:w-44'
            : undefined
        }
        aria-sort={current ? (sort.ascending ? 'ascending' : 'descending') : undefined}
      >
        <Button
          variant='ghost'
          size='sm'
          type='button'
          className='p-0 text-xs'
          onClick={() => {
            setPage(0);
            setSort({ field, ascending: current ? !sort.ascending : field === 'name' });
          }}
        >
          {title}{' '}
          <Icon name={current ? (sort.ascending ? 'arrow-up' : 'arrow-down') : 'arrow-up-down'} size={13} />
        </Button>
      </TableHead>
    );
  }
  return (
    <section className='scroll-mt-2' aria-label='File list'>
      <div className='mb-2 flex flex-wrap items-center gap-2'>
        <label className='flex h-9 w-full max-w-80 items-center gap-2 rounded-md border border-input bg-card px-2 text-muted-foreground focus-within:outline-2 focus-within:outline-ring max-sm:flex-1'>
          <Icon name='search' size={16} />
          <input
            type='search'
            className='size-full min-w-0 text-sm text-foreground outline-none max-sm:text-base'
            aria-label='Search files'
            placeholder='Search files'
            value={search}
            onChange={(e) => {
              setPage(0);
              setSearch(e.target.value);
            }}
          />
        </label>
        <label className='flex items-center gap-1 text-xs text-muted-foreground [&_select]:h-9 [&_select]:max-w-32 [&_select]:bg-card [&_select]:text-foreground'>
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
            {Object.entries(documentKinds).map(([value, [label]]) => (
              <option key={value} value={value}>
                {label}
              </option>
            ))}
          </select>
        </label>
        <div className='ms-auto flex items-center gap-1.5 max-[345px]:[&_svg]:hidden'>
          {section === 'files' && (
            <>
              <Button variant='outline' disabled={busy} onClick={onUpload}>
                Upload
              </Button>
              <Button
                variant='outline'
                disabled={busy}
                onClick={() => onEdit({ action: 'folder', parent: folder })}
              >
                New folder
              </Button>
            </>
          )}
          <Button variant='outline' type='button' disabled={refreshing || busy} onClick={() => refresh()}>
            <Icon name='refresh-cw' size={15} />
            {refreshing ? 'Refreshing…' : 'Refresh'}
          </Button>
        </div>
      </div>
      {selected.length ? (
        <Table>
          <TableHeader>
            <TableRow>
              {sortHeader('name', 'Name')}
              {sortHeader('date', 'Modified')}
              <TableHead scope='col' className='w-14 max-[380px]:w-12 sm:w-[4.4rem]'>
                <span className='sr-only'>Actions</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {selected.slice(start, start + pageSize).map((doc) => (
              <FileRow
                key={doc.id}
                doc={doc}
                busy={busy}
                download={download}
                onEdit={onEdit}
                onChange={onChange}
                onExport={onExport}
                showLocation={!!query || section === 'favorites'}
              />
            ))}
          </TableBody>
        </Table>
      ) : (
        <p className='mt-4 text-sm text-muted-foreground'>{empty}</p>
      )}
      {last > 0 && (
        <nav
          className='mt-3 flex items-center gap-2 text-xs text-muted-foreground [&>span]:me-auto'
          aria-label='File pages'
        >
          <span>
            {start + 1} to {Math.min(start + pageSize, selected.length)} of {selected.length}
          </span>
          <Button variant='outline' disabled={!currentPage} onClick={() => setPage(currentPage - 1)}>
            Previous
          </Button>
          <Button variant='outline' disabled={currentPage === last} onClick={() => setPage(currentPage + 1)}>
            Next
          </Button>
        </nav>
      )}
    </section>
  );
}
