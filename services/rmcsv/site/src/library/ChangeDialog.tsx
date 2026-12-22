import { useLayoutEffect, useMemo, useRef, useState } from 'react';

import { Input } from '@/components/ui/input';
import { Button } from '@/components/ui/button';

import { destinationFolders, destinationPage } from './destinationFolders';
import type { LibraryChange, LibraryDocument } from './types';

export type Edit =
  | { action: 'folder'; parent: string }
  | { action: 'rename' | 'move' | 'restore' | 'trash'; doc: LibraryDocument };
const title = {
  folder: 'New folder',
  rename: 'Rename',
  move: 'Move to folder',
  restore: 'Restore from Trash',
  trash: 'Move to Trash',
};
export function ChangeDialog({
  edit,
  docs,
  parent,
  busy,
  notice,
  onSubmit,
  onClose,
}: {
  edit: Edit;
  docs: ReadonlyMap<string, LibraryDocument>;
  parent: string;
  busy: boolean;
  notice: string;
  onSubmit: (value: LibraryChange) => void;
  onClose: () => void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const entry = 'doc' in edit ? edit.doc : null;
  const [name, setName] = useState(edit.action === 'rename' ? edit.doc.title : '');
  const [destination, setDestination] = useState(() =>
    entry && docs.get(entry.parent)?.trash === false ? entry.parent : '',
  );
  const [search, setSearch] = useState('');
  const [page, setPage] = useState<number | null>(null);
  const moving = edit.action === 'move' || edit.action === 'restore';
  const named = edit.action === 'folder' || edit.action === 'rename';
  useLayoutEffect(() => {
    const dialogElement = dialog.current!;
    const opener = document.activeElement;
    dialogElement.showModal();
    return () => {
      dialogElement.close();
      if (opener instanceof HTMLElement && opener.isConnected) opener.focus({ preventScroll: true });
    };
  }, []);
  const excluded = entry?.kind === 'folder' ? entry.id : undefined;
  const folders = useMemo(() => (moving ? destinationFolders(docs, excluded) : []), [docs, excluded, moving]);
  const {
    choices,
    total,
    current: currentPage,
    last,
    start,
    missing,
    visible,
  } = useMemo(
    () => destinationPage(folders, search, destination, page),
    [folders, search, destination, page],
  );
  // A sync can move or rename the item while its dialog is open.
  const current = entry && docs.get(entry.id);
  const changed =
    edit.action === 'folder'
      ? edit.parent !== parent
      : !current ||
        current.title !== edit.doc.title ||
        current.parent !== edit.doc.parent ||
        current.trash !== edit.doc.trash ||
        current.inheritedTrash !== edit.doc.inheritedTrash ||
        current.kind !== edit.doc.kind;
  const missingDestination = moving && !visible;
  const blocked =
    busy ||
    changed ||
    missingDestination ||
    (named && !name.trim()) ||
    (edit.action === 'rename' && name.trim() === entry?.title) ||
    (edit.action === 'move' && destination === edit.doc.parent);
  function submit() {
    if (blocked) return;
    if (edit.action === 'folder') onSubmit({ action: 'folder', parent, name: name.trim() });
    else if (edit.action === 'rename')
      onSubmit({ action: 'rename', document: edit.doc.id, name: name.trim() });
    else if (edit.action === 'trash') onSubmit({ action: 'trash', document: edit.doc.id });
    else onSubmit({ action: edit.action, document: edit.doc.id, parent: destination });
  }
  return (
    <dialog
      ref={dialog}
      className='fixed inset-0 m-auto w-[min(28rem,90vw)] rounded-lg border border-border bg-card p-5 text-foreground backdrop:bg-black/35'
      aria-labelledby='change-title'
      onCancel={(e) => {
        e.preventDefault();
        onClose();
      }}
    >
      <form
        className='grid grid-cols-1 gap-4'
        onSubmit={(e) => {
          e.preventDefault();
          submit();
        }}
      >
        <h2 className='text-lg font-semibold' id='change-title'>
          {title[edit.action]}
        </h2>
        {entry && edit.action !== 'rename' && <p className='wrap-anywhere'>{entry.title}</p>}
        {named && (
          <label className='grid gap-2' htmlFor='change-name'>
            Name
            <Input
              id='change-name'
              required
              maxLength={200}
              value={name}
              onFocus={(e) => e.currentTarget.select()}
              onChange={(e) => setName(e.target.value)}
            />
          </label>
        )}
        {moving && (
          <>
            <label className='grid gap-2' htmlFor='folder-search'>
              Find a folder
              <Input
                id='folder-search'
                type='search'
                value={search}
                onChange={(e) => {
                  setSearch(e.target.value);
                  setPage(null);
                }}
              />
            </label>
            <label className='grid gap-2'>
              Destination
              <select
                key={currentPage}
                className='w-full min-w-0 rounded-md border border-input bg-card p-2'
                value={destination}
                size={Math.min(6, Math.max(2, choices.length + Number(missingDestination)))}
                onChange={(e) => setDestination(e.target.value)}
              >
                {missingDestination && (
                  <option disabled value={destination}>
                    {choices.length ? 'Choose a destination' : 'No matching folders'}
                  </option>
                )}
                {choices.map((f) => (
                  <option key={f.id} value={f.id}>
                    {f.path}
                  </option>
                ))}
              </select>
            </label>
            {last > 0 && (
              <div className='flex flex-wrap items-center gap-2'>
                <span className='mr-auto text-sm' aria-live='polite'>
                  {start + 1} to {start + choices.length} of {total}
                </span>
                <Button
                  type='button'
                  size='sm'
                  variant='outline'
                  disabled={!currentPage}
                  onClick={() => setPage(currentPage - 1)}
                >
                  Previous
                </Button>
                <Button
                  type='button'
                  size='sm'
                  variant='outline'
                  disabled={currentPage === last}
                  onClick={() => setPage(currentPage + 1)}
                >
                  Next
                </Button>
              </div>
            )}
          </>
        )}
        {changed ? (
          <output>This item changed during sync. Close this dialog and try again.</output>
        ) : moving && missing && !search.trim() ? (
          <output>That folder is no longer available. Choose another destination.</output>
        ) : notice ? (
          <output>{notice}</output>
        ) : null}
        <div className='flex justify-end gap-2'>
          <Button variant='outline' type='button' onClick={onClose}>
            Cancel
          </Button>
          <Button variant='outline' type='submit' disabled={blocked}>
            {busy
              ? 'Saving…'
              : edit.action === 'folder'
                ? 'Create folder'
                : edit.action === 'trash'
                  ? 'Move to Trash'
                  : 'Save'}
          </Button>
        </div>
      </form>
    </dialog>
  );
}
