import type { Access } from '../protocol/types';
import {
  dismissConflict,
  getChange,
  getChangeIndex,
  maxChanges,
  sendChange,
  type PendingChange,
} from './changes';
import { dependencies, projectDocuments, type PendingItem } from './pendingDocuments';
import type { Library, SignedLibrary } from './types';
import { storedZip } from './zip';
import { createPageCollection } from '../pdf-tools/pageCollection';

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

function overlay(state: SessionChanges, access: Access): Library {
  const base = state.base!;
  const { docs, issues, uploads } = projectDocuments(base.docs, state.ownTrash, state.items, original);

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
      full.entry.mcpFolder !== entry.mcpFolder ||
      full.entry.base !== entry.base
    ) {
      throw Error('The encrypted upload does not match its library entry.');
    }
    return full.file;
  }
  const view: Library = {
    ...base,
    collection: state.view?.collection ?? createPageCollection(base.head.vault),
    docs,
    issues,
    remainingChanges: maxChanges - state.items.length,
    submitChange(change, file, signal, authorize) {
      return ordered(state, async () => {
        signal.throwIfAborted();
        // A new file has no existing tablet metadata to overwrite. PDF drafts
        // and later files in a batch can outlive the revision they were opened on.
        const baseline = change.action === 'upload' ? state.base! : base;
        const currentDocs = state.view!.docs;
        if ('parent' in change && change.parent) {
          const folder = currentDocs.get(change.parent);
          if (folder?.kind !== 'folder' || folder.trash)
            throw Error('The destination folder is unavailable.');
        }
        const requireCurrent = async () => {
          signal.throwIfAborted();
          await authorize?.();
          if (state.base !== baseline)
            throw Error('The library changed. Open the current revision and try again.');
        };
        if (!state.writable) throw Error('Update the storage service to save changes from the website.');
        const item = await sendChange(
          access,
          baseline.head.signature,
          change,
          file,
          dependencies(state.items, currentDocs, change),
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
      if (format === ext) return original(entry, signal);
      if (format !== 'rmdoc') throw Error('That original format is unavailable.');
      return storedZip(
        view.files(id).map((path) => ({ path })),
        (f) => view.readFile(id, f.path, undefined, signal),
      );
    },
  };
  return view;
}
export function signedLibrary(access: Access): SignedLibrary {
  const base = session(access).base;
  if (!base) throw Error('Open the library first.');
  return base;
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
      if (old?.entry && (!old.entry.mcpExpires || old.entry.mcpExpires > Date.now() / 1000)) {
        next.push(old.conflict === !!row.conflict ? old : { ...old, conflict: !!row.conflict });
        continue;
      }
      try {
        const item = await getChange(access, row, false, signal);
        if (item) next.push({ id: row.id, entry: item.entry, conflict: !!row.conflict });
      } catch {
        signal?.throwIfAborted();
        // A corrupt or old-key change must not keep the verified notebook library from opening.
        next.push(
          old && !old.entry && old.conflict === !!row.conflict
            ? old
            : { id: row.id, conflict: !!row.conflict },
        );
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
