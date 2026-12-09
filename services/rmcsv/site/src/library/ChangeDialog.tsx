import { useEffect, useRef, useState } from 'react';
import type { LibraryChange, LibraryDocument } from './types';

export type Edit =
  | { action: 'folder' }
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
  const moving = edit.action === 'move' || edit.action === 'restore';
  const named = edit.action === 'folder' || edit.action === 'rename';
  useEffect(() => {
    const d = dialog.current;
    d?.showModal();
    return () => d?.close();
  }, []);
  function validFolder(folder: LibraryDocument) {
    if (folder.kind !== 'folder' || folder.trash) return false;
    let current: LibraryDocument | undefined = folder;
    const seen = new Set<string>();
    while (current) {
      if (current.id === entry?.id || seen.has(current.id)) return false;
      seen.add(current.id);
      current = docs.get(current.parent);
    }
    return true;
  }
  const folders = moving
    ? [...docs.values()]
        .filter(validFolder)
        .map((d) => ({ id: d.id, path: [d.folder, d.title].filter(Boolean).join(' / ') }))
        .sort((a, b) => a.path.localeCompare(b.path))
    : [];
  const choices = [{ id: '', path: 'Library' }, ...folders].filter(
    (f) => !search || f.path.toLocaleLowerCase().includes(search.toLocaleLowerCase()) || f.id === destination,
  );
  function submit() {
    if (busy) return;
    if (edit.action === 'folder') onSubmit({ action: 'folder', parent, name: name.trim() });
    else if (edit.action === 'rename')
      onSubmit({ action: 'rename', document: edit.doc.id, name: name.trim() });
    else if (edit.action === 'trash') onSubmit({ action: 'trash', document: edit.doc.id });
    else onSubmit({ action: edit.action, document: edit.doc.id, parent: destination });
  }
  return (
    <dialog
      ref={dialog}
      className='library-dialog'
      aria-labelledby='change-title'
      onCancel={(e) => {
        e.preventDefault();
        if (!busy) onClose();
      }}
    >
      <form
        onSubmit={(e) => {
          e.preventDefault();
          submit();
        }}
      >
        <h2 id='change-title'>{title[edit.action]}</h2>
        {entry && <p>{entry.title}</p>}
        {named && (
          <label>
            Name
            <input required maxLength={200} value={name} onChange={(e) => setName(e.target.value)} />
          </label>
        )}
        {moving && (
          <>
            <label>
              Find a folder
              <input type='search' value={search} onChange={(e) => setSearch(e.target.value)} />
            </label>
            <label>
              Destination
              <select
                value={destination}
                size={Math.min(6, Math.max(2, choices.length))}
                onChange={(e) => setDestination(e.target.value)}
              >
                {choices.map((f) => (
                  <option key={f.id} value={f.id}>
                    {f.path}
                  </option>
                ))}
              </select>
            </label>
          </>
        )}
        {notice && <output>{notice}</output>}
        <div className='change-actions'>
          <button type='button' className='workspace-button' disabled={busy} onClick={onClose}>
            Cancel
          </button>
          <button
            type='submit'
            className='workspace-button'
            disabled={
              busy || (named && !name.trim()) || (edit.action === 'move' && destination === edit.doc.parent)
            }
          >
            {busy
              ? 'Saving…'
              : edit.action === 'folder'
                ? 'Create folder'
                : edit.action === 'trash'
                  ? 'Move to Trash'
                  : 'Save'}
          </button>
        </div>
      </form>
    </dialog>
  );
}
