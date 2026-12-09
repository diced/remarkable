import type { Access } from '../protocol/types';
import { dismissConflict, getChange, getChangeIndex, sendChange, type PendingChange } from './changes';
import type { Library, LibraryChange, LibraryDocument, SignedLibrary, SyncIssue } from './types';
import { storedZip } from './zip';

interface PendingItem {
  id: string;
  entry?: PendingChange;
  conflict: boolean;
}
interface SessionChanges {
  items: PendingItem[];
  queue: Promise<void>;
  writable?: boolean;
  base?: SignedLibrary;
  view?: Library;
  ownTrash: ReadonlySet<string>;
  localFile?: { id: string; file: Blob };
}
const sessions = new WeakMap<Access, SessionChanges>();
function session(access: Access): SessionChanges {
  let state = sessions.get(access);
  if (!state) {
    state = { items: [], queue: Promise.resolve(), ownTrash: new Set() };
    sessions.set(access, state);
  }
  return state;
}
// Keep our own writes ordered with polling. A delayed index cannot erase an upload just saved here.
function ordered<T>(state: SessionChanges, task: () => Promise<T>): Promise<T> {
  const result = state.queue.then(task);
  state.queue = result.then(
    () => {},
    () => {},
  );
  return result;
}

function documentID(entry: PendingChange): string {
  if ('document' in entry.change) return entry.change.document;
  const id = entry.id;
  return [
    id.slice(0, 8),
    id.slice(8, 12),
    '4' + id.slice(13, 16),
    '8' + id.slice(17, 20),
    id.slice(20, 32),
  ].join('-');
}
function ancestors(docs: ReadonlyMap<string, LibraryDocument>, id: string) {
  const found = new Set<string>();
  let next = docs.get(id);
  while (next && !found.has(next.id) && found.size < 128) {
    found.add(next.id);
    next = docs.get(next.parent);
  }
  return found;
}
function dependencies(state: SessionChanges, change: LibraryChange) {
  const docs = state.view!.docs;
  const targets = new Set([
    ...('document' in change ? ancestors(docs, change.document) : []),
    ...('parent' in change ? ancestors(docs, change.parent) : []),
  ]);
  return state.items
    .filter(({ entry, conflict }) => entry && !conflict && targets.has(documentID(entry)))
    .map(({ id }) => id);
}
function overlay(state: SessionChanges, access: Access): Library {
  const base = state.base!;
  const docs = new Map(base.docs);
  const ownTrash = new Set(state.ownTrash);
  const uploads = new Map<string, PendingChange>();
  const blocked = new Set<string>();
  const issues: SyncIssue[] = [];
  for (const { id, entry, conflict } of state.items) {
    const c = entry?.change;
    const target = entry ? documentID(entry) : '';
    const name = c && 'name' in c ? c.name : docs.get(target)?.title || 'Library item';
    const doc = docs.get(target);
    // When the tablet has published but has yet to remove the proposal, keep the actual native files.
    if (
      conflict ||
      !entry ||
      !c ||
      entry.dependsOn.some((dep) => blocked.has(dep)) ||
      ('document' in c && !doc) ||
      ('parent' in c &&
        c.parent &&
        (docs.get(c.parent)?.kind !== 'folder' || ancestors(docs, c.parent).has(target)))
    ) {
      blocked.add(id);
      issues.push({
        id,
        name,
        dismissible: conflict,
        original:
          c?.action === 'upload' && entry
            ? { filename: c.name + '.' + c.format, read: (signal) => original(entry, signal) }
            : undefined,
        message: conflict
          ? 'Could not sync this change to the tablet.'
          : entry
            ? 'Waiting for a related library change.'
            : 'Could not open this encrypted change.',
      });
      continue;
    }
    if (c.action === 'upload' || c.action === 'folder') {
      if (doc) continue;
      const kind = c.action === 'folder' ? 'folder' : c.format === 'rmdoc' ? 'notebook' : c.format;
      docs.set(target, {
        id: target,
        title: c.name,
        parent: c.parent,
        kind,
        folder: '',
        trash: false,
        pinned: false,
        modified: entry.created,
      });
      if (c.action === 'upload') uploads.set(target, entry);
      continue;
    }
    const updated = { ...doc!, modified: entry.created ?? doc!.modified };
    switch (c.action) {
      case 'rename':
        updated.title = c.name;
        break;
      case 'favorite':
        updated.pinned = c.favorite;
        break;
      case 'trash':
        updated.parent = 'trash';
        ownTrash.add(target);
        break;
      case 'restore':
        ownTrash.delete(target);
        updated.parent = c.parent;
        break;
      case 'move':
        updated.parent = c.parent;
        break;
    }
    docs.set(target, updated);
  }
  if (state.items.length)
    for (const [id, doc] of docs) {
      const parents = [...ancestors(docs, doc.parent)];
      const folder = parents
        .map((p) => docs.get(p)!.title)
        .reverse()
        .join('/');
      const trash = ownTrash.has(id) || parents.some((p) => ownTrash.has(p));
      if (doc.folder !== folder || doc.trash !== trash) docs.set(id, { ...doc, folder, trash });
    }

  // Keep only the last user-selected original; other files are decrypted on demand.
  async function original(entry: PendingChange, signal?: AbortSignal) {
    signal?.throwIfAborted();
    if (state.localFile?.id === entry.id) return state.localFile.file;
    const full = await getChange(access, { id: entry.id }, true, signal);
    signal?.throwIfAborted();
    if (!full?.file) throw Error('This upload has synced. Refresh the library to open the tablet copy.');
    if (
      entry.change.action !== 'upload' ||
      full.entry.change.action !== 'upload' ||
      full.entry.change.format !== entry.change.format ||
      full.entry.change.name !== entry.change.name ||
      full.entry.change.parent !== entry.change.parent ||
      full.entry.base !== entry.base
    ) {
      throw Error('The encrypted upload does not match its library entry.');
    }
    return full.file;
  }
  const view: Library = {
    ...base,
    docs,
    issues,
    submitChange(change, file, signal, authorize) {
      return ordered(state, async () => {
        const requireCurrent = async () => {
          signal.throwIfAborted();
          await authorize?.();
          if (state.base !== base)
            throw Error('The library changed. Open the current revision and try again.');
        };
        if (!state.writable) throw Error('Update the storage service to save changes from the website.');
        const item = await sendChange(
          access,
          base.head.signature,
          change,
          file,
          dependencies(state, change),
          signal,
          requireCurrent,
        );
        signal.throwIfAborted();
        state.items.push({ id: item.id, entry: item, conflict: false });
        if (file) state.localFile = { id: item.id, file };
        state.view = overlay(state, access);
        return item.id;
      });
    },
    dismissIssue(id, signal, authorize) {
      return ordered(state, async () => {
        signal.throwIfAborted();
        await authorize?.();
        if (!state.items.some((item) => item.id === id && item.conflict)) return;
        await dismissConflict(access, id, signal);
        signal.throwIfAborted();
        state.items = state.items.filter((item) => item.id !== id);
        if (state.localFile?.id === id) delete state.localFile;
        state.view = overlay(state, access);
      });
    },
    files(id) {
      const entry = uploads.get(id);
      if (entry?.change.action !== 'upload') return base.files(id);
      if (entry.change.format === 'rmdoc') return [];
      return [id + '.content', id + '.metadata', id + '.' + entry.change.format];
    },
    async readFile(id, path, limit = 256 << 20, signal) {
      const entry = uploads.get(id);
      if (entry?.change.action !== 'upload') return base.readFile(id, path, limit, signal);
      signal?.throwIfAborted();
      if (entry.change.format === 'rmdoc')
        throw Error('Download the original .rmdoc now or open its pages after the tablet syncs.');
      if (!view.files(id).includes(path)) throw Error('File unavailable for this document.');
      const doc = docs.get(id)!;
      let blob: Blob;
      if (path === id + '.content')
        blob = new Blob([
          JSON.stringify({
            fileType: entry.change.format,
            formatVersion: 1,
            pages: [],
            pageCount: 0,
            orientation: 'portrait',
          }),
        ]);
      else if (path === id + '.metadata')
        blob = new Blob([
          JSON.stringify({
            type: 'DocumentType',
            visibleName: doc.title,
            parent: doc.parent,
            pinned: doc.pinned,
            lastModified: doc.modified,
          }),
        ]);
      else blob = await original(entry, signal);
      if (!Number.isSafeInteger(limit) || limit < blob.size)
        throw Error('Document file exceeds its size limit.');
      const bytes = new Uint8Array(await blob.arrayBuffer());
      signal?.throwIfAborted();
      return bytes;
    },
    async download(id, format, signal) {
      const entry = uploads.get(id);
      if (entry?.change.action !== 'upload') return base.download(id, format, signal);
      const ext = entry.change.format;
      if (
        (format === true && ext === 'pdf') ||
        (format === 'epub' && ext === 'epub') ||
        (format === false && ext === 'rmdoc')
      )
        return original(entry, signal);
      if (format !== false) throw Error('That original format is unavailable.');
      return storedZip(
        view.files(id).map((path) => ({ path })),
        (f) => view.readFile(id, f.path, undefined, signal),
      );
    },
  };
  return view;
}
export function currentLibrary(access: Access): Library {
  const view = session(access).view;
  if (!view) throw Error('Open the library first.');
  return view;
}
export function withWebChanges(
  access: Access,
  signal: AbortSignal | undefined,
  signed: () => Promise<{ base: SignedLibrary; ownTrash: ReadonlySet<string> }>,
) {
  const state = session(access);
  return ordered(state, async () => {
    signal?.throwIfAborted();
    const rows = await getChangeIndex(access, signal);
    const existing = new Map(state.items.map((item) => [item.id, item]));
    const next: PendingItem[] = [];
    // Older uploads have no encrypted preview. Decode them one at a time to bound memory use.
    for (const row of rows ?? []) {
      const old = existing.get(row.id);
      if (old?.entry) {
        next.push(old.conflict === !!row.conflict ? old : { ...old, conflict: !!row.conflict });
        continue;
      }
      try {
        const item = await getChange(access, row, false, signal);
        if (item) next.push({ id: row.id, entry: item.entry, conflict: !!row.conflict });
      } catch {
        signal?.throwIfAborted();
        // A corrupt or old-key change must not keep the verified notebook library from opening.
        next.push({ id: row.id, conflict: !!row.conflict });
      }
    }
    // The publisher commits the signed head before dropping a change from this index.
    const { base, ownTrash } = await signed();
    signal?.throwIfAborted();
    state.writable = rows !== null;
    if (
      state.view &&
      base === state.base &&
      next.length === state.items.length &&
      next.every((item, i) => state.items[i] === item)
    )
      return state.view;
    state.base = base;
    state.ownTrash = ownTrash;
    state.items = next;
    if (state.localFile && !next.some((item) => item.id === state.localFile?.id)) delete state.localFile;
    return (state.view = overlay(state, access));
  });
}
