import { useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent } from 'react';

import { Table, TableHeader, TableBody, TableHead, TableRow } from '@/components/ui/table';
import { Button } from '@/components/ui/button';

import { Icon } from '../components/Icon';
import type { Route } from '../app/useRoute';
import { moveInGrid } from '../lib/grid';
import { preference, save } from '../viewer/preferences';

import { documentKinds } from './documentKinds';
import { FileRow, type RowActions } from './FileRow';
import type { Download, Library, LibraryDocument } from './types';

export type Sort = { field: 'name' | 'date'; ascending: boolean };
type FolderPath = Pick<Route, 'section' | 'folder'> & { docs: Library['docs'] };
const collator = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' });
const pageSize = 40;

export function savedSort(): Sort {
  const [field, order] = preference('sort').split('/');
  return { field: field === 'date' ? 'date' : 'name', ascending: order !== 'desc' };
}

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

  const labels = new Map<LibraryDocument, { title: string; path: string }>();
  let sorted: { query: string; rows: LibraryDocument[] } | undefined;
  return (query: string) => {
    const words = query.split(/\s+/);
    function matches(doc: LibraryDocument) {
      let label = labels.get(doc);
      if (!label) {
        const title = doc.title.normalize().toLocaleLowerCase();
        label = { title, path: title + ' ' + doc.folder.normalize().toLocaleLowerCase() };
        labels.set(doc, label);
      }
      return words.every((word) => label.path.includes(word));
    }

    // Keep the sorted candidates independent of relevance as the search narrows.
    if (!sorted || !query.includes(sorted.query)) {
      const selected = query ? rows.filter(matches) : rows.slice();
      sorted = { query, rows: selected.sort(compare) };
    }
    const selected = query === sorted.query ? sorted.rows : sorted.rows.filter(matches);
    if (!query || selected.length < 2) return selected;
    // Keep the chosen sort within each group. A file named Notes should win
    // over a folder called Notes and the files inside it.
    const files: LibraryDocument[] = [],
      folders: LibraryDocument[] = [];
    const named: LibraryDocument[] = [],
      nested: LibraryDocument[] = [];
    for (const doc of selected) {
      const { title } = labels.get(doc)!;
      if (title === query) {
        if (doc.kind === 'folder') folders.push(doc);
        else files.push(doc);
      } else if (words.every((word) => title.includes(word))) named.push(doc);
      else nested.push(doc);
    }
    return files.concat(folders, named, nested);
  };
}

type CollectionProps = FolderPath &
  RowActions & {
    opened: string;
    dropFolder?: string;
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
  opened,
  dropFolder,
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
  const list = useRef<HTMLElement>(null);
  const input = useRef<HTMLInputElement>(null);
  const [search, setSearch] = useState('');
  const [type, setType] = useState('');
  const [page, setPage] = useState(0);
  const query = search.trim().normalize().toLocaleLowerCase();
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
  const visible = selected.slice(start, start + pageSize);
  const restoreFocus = useRef('');
  useLayoutEffect(() => {
    if (opened) {
      restoreFocus.current = opened;
      return;
    }
    if (!restoreFocus.current) return;
    // Sync can move the row to a different page while its document is open.
    const index = selected.findIndex((item) => item.id === restoreFocus.current);
    if (index >= 0 && Math.floor(index / pageSize) !== currentPage) {
      setPage(Math.floor(index / pageSize));
      return;
    }
    const target = document.getElementById('name-' + restoreFocus.current) ?? list.current;
    restoreFocus.current = '';
    target?.focus({ preventScroll: true });
    target?.scrollIntoView({ block: 'nearest' });
  }, [opened, selected, currentPage]);
  const empty =
    query || type
      ? 'No matching files.'
      : section === 'favorites'
        ? 'No favorites.'
        : section === 'trash'
          ? 'Trash is empty.'
          : 'This folder is empty.';

  function changePage(next: number) {
    setPage(next);
    list.current?.focus({ preventScroll: true });
    list.current?.scrollIntoView({ block: 'start' });
  }

  function navigate(event: KeyboardEvent<HTMLElement>) {
    if (
      event.defaultPrevented ||
      event.nativeEvent.isComposing ||
      event.metaKey ||
      event.ctrlKey ||
      event.altKey ||
      event.shiftKey
    )
      return;
    const { target, key } = event;
    if (target === input.current) {
      const first = visible[0] && document.getElementById('name-' + visible[0].id);
      if (!first) return;
      if (key === 'ArrowDown') first.focus();
      else if (key === 'Enter' && searching && !event.repeat) first.click();
      else return;
    } else {
      if (!(target instanceof HTMLAnchorElement)) return;
      const row = visible.findIndex((doc) => target.id === 'name-' + doc.id);
      if (row < 0) return;
      const index = start + row;
      if (key === 'Escape' || (key === 'ArrowUp' && !index)) input.current?.focus();
      else {
        if (key === 'ArrowLeft' || key === 'ArrowRight') return;
        const position = moveInGrid(key, index + 1, selected.length, 1, pageSize);
        if (position === undefined || position === index + 1) return;
        const next = position - 1;
        const id = selected[next].id;
        const page = Math.floor(next / pageSize);
        if (page === currentPage) document.getElementById('name-' + id)?.focus();
        else {
          restoreFocus.current = id;
          setPage(page);
        }
      }
    }
    event.preventDefault();
  }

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
            const ascending = current ? !sort.ascending : field === 'name';
            save('sort', field + (ascending ? '/asc' : '/desc'));
            setSort({ field, ascending });
          }}
        >
          {title}{' '}
          <Icon name={current ? (sort.ascending ? 'arrow-up' : 'arrow-down') : 'arrow-up-down'} size={13} />
        </Button>
      </TableHead>
    );
  }
  return (
    <section ref={list} tabIndex={-1} className='scroll-mt-2 focus:outline-none' aria-label='File list'>
      <div className='mb-2 flex flex-wrap items-center gap-2'>
        <label className='flex h-9 w-full max-w-80 items-center gap-2 rounded-md border border-input bg-card px-2 text-muted-foreground focus-within:outline-2 focus-within:outline-ring max-sm:flex-1'>
          <Icon name='search' size={16} />
          <input
            ref={input}
            onKeyDown={navigate}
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
      {searching && selected.length > 0 && (
        <output className='mb-1 block text-xs text-muted-foreground'>
          {selected.length === 1 ? '1 match' : selected.length + ' matches'}
        </output>
      )}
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
          <TableBody onKeyDown={navigate}>
            {visible.map((doc) => (
              <FileRow
                key={doc.id}
                doc={doc}
                busy={busy}
                dropTarget={dropFolder === doc.id}
                download={download}
                onEdit={onEdit}
                onChange={onChange}
                onExport={onExport}
                location={
                  !query && section !== 'favorites'
                    ? 'hidden'
                    : doc.trash || (section === 'files' && folder === doc.parent)
                      ? 'plain'
                      : 'link'
                }
              />
            ))}
          </TableBody>
        </Table>
      ) : (
        <div className='mt-4 flex items-center gap-2 text-sm text-muted-foreground'>
          <output>{empty}</output>
          {(query || type) && (
            <Button
              type='button'
              variant='outline'
              size='sm'
              onClick={() => {
                setSearch('');
                setType('');
                setPage(0);
                input.current?.focus();
              }}
            >
              Clear filters
            </Button>
          )}
        </div>
      )}
      {last > 0 && (
        <nav
          className='mt-3 flex items-center gap-2 text-xs text-muted-foreground [&>span]:me-auto'
          aria-label='File pages'
        >
          <span aria-live='polite'>
            {start + 1} to {Math.min(start + pageSize, selected.length)} of {selected.length}
          </span>
          <Button variant='outline' disabled={!currentPage} onClick={() => changePage(currentPage - 1)}>
            Previous
          </Button>
          <Button
            variant='outline'
            disabled={currentPage === last}
            onClick={() => changePage(currentPage + 1)}
          >
            Next
          </Button>
        </nav>
      )}
    </section>
  );
}
