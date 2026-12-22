import type { PendingChange } from './changes';
import type { Library, LibraryChange, LibraryDocument, SyncIssue } from './types';

export interface PendingItem {
  id: string;
  entry?: PendingChange;
  conflict: boolean;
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
export function dependencies(items: readonly PendingItem[], docs: Library['docs'], change: LibraryChange) {
  // The tablet checks the full membership snapshot before trashing a folder.
  // Include earlier queued edits that the user already saw in this snapshot.
  const wholeLibrary = change.action === 'trash' && docs.get(change.document)?.kind === 'folder';
  const targets = new Set([
    ...('document' in change ? ancestors(docs, change.document) : []),
    ...('parent' in change ? ancestors(docs, change.parent) : []),
  ]);
  return items
    .filter(({ entry, conflict }) => entry && !conflict && (wholeLibrary || targets.has(documentID(entry))))
    .map(({ id }) => id);
}

// Siblings share the same display path and inherited trash state.
function refreshPaths(docs: Map<string, LibraryDocument>, ownTrash: ReadonlySet<string>) {
  const folders = new Map<string, { path: string; trash: boolean }>();
  for (const [id, doc] of docs) {
    let folder = folders.get(doc.parent);
    if (!folder) {
      const parents = [...ancestors(docs, doc.parent)];
      folder = {
        path: parents
          .reverse()
          .map((id) => docs.get(id)!.title)
          .join('/'),
        trash: parents.some((id) => ownTrash.has(id)),
      };
      folders.set(doc.parent, folder);
    }
    const direct = ownTrash.has(id);
    const trash = direct || folder.trash;
    const inheritedTrash = folder.trash && !direct;
    if (doc.folder !== folder.path || doc.trash !== trash || doc.inheritedTrash !== inheritedTrash)
      docs.set(id, { ...doc, folder: folder.path, trash, inheritedTrash });
  }
}

// Resolve paths against the signed library only. Duplicate names at any
// level are ambiguous, even when just one sibling has the requested child.
function indexFolders(signed: Library['docs']) {
  const folders = new Map<string, string | null>();
  for (const doc of signed.values()) {
    if (doc.kind !== 'folder' || doc.trash) continue;
    const key = doc.parent + '\0' + doc.title;
    folders.set(key, folders.has(key) ? null : doc.id);
  }
  return (path: string) => {
    let parent = '';
    for (const name of path.split('/')) {
      const id = folders.get(parent + '\0' + name);
      if (!id) return null;
      parent = id;
    }
    return parent;
  };
}

export function projectDocuments(
  signed: Library['docs'],
  signedTrash: ReadonlySet<string>,
  items: readonly PendingItem[],
  original: (entry: PendingChange, signal?: AbortSignal) => Promise<Blob>,
) {
  const uploads = new Map<string, PendingChange>();
  const issues: SyncIssue[] = [];
  if (!items.length) return { docs: signed, uploads, issues };

  const docs = new Map(signed);
  const ownTrash = new Set(signedTrash);
  const blocked = new Set<string>();
  let resolveFolder: ReturnType<typeof indexFolders> | undefined;
  let hierarchyChanged = false;
  for (const { id, entry, conflict } of items) {
    const c = entry?.change;
    const target = entry ? documentID(entry) : '';
    const doc = docs.get(target);
    let destination: string | null | undefined;
    if (entry?.mcpFolder && !doc) {
      resolveFolder ??= indexFolders(signed);
      destination = resolveFolder(entry.mcpFolder);
    }
    // When the tablet has published but has yet to remove the proposal, keep the actual native files.
    if (
      conflict ||
      !entry ||
      !c ||
      destination === null ||
      entry.dependsOn.some((dep) => blocked.has(dep)) ||
      ('document' in c && !doc) ||
      (entry.mcpExpires !== undefined &&
        (doc?.trash ||
          !signed.has(target) ||
          signed.get(target)?.trash ||
          ('parent' in c &&
            c.parent &&
            (signed.get(c.parent)?.kind !== 'folder' ||
              signed.get(c.parent)?.trash ||
              docs.get(c.parent)?.trash)))) ||
      ('parent' in c &&
        c.parent &&
        (docs.get(c.parent)?.kind !== 'folder' || ancestors(docs, c.parent).has(target)))
    ) {
      blocked.add(id);
      issues.push({
        id,
        name: c && 'name' in c ? c.name : doc?.title || 'Library item',
        dismissible: conflict,
        original:
          c?.action === 'upload' && entry
            ? { filename: c.name + '.' + c.format, read: (signal) => original(entry, signal) }
            : undefined,
        message: conflict
          ? 'Could not sync this change to the tablet.'
          : destination === null
            ? 'The destination folder is missing or ambiguous.'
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
        version: entry.id,
        title: c.name,
        parent: destination ?? c.parent,
        kind,
        folder: '',
        trash: false,
        inheritedTrash: false,
        pinned: false,
        modified: entry.created,
      });
      hierarchyChanged = true;
      if (c.action === 'upload') uploads.set(target, entry);
      continue;
    }
    const updated = { ...doc!, modified: entry.created ?? doc!.modified };
    switch (c.action) {
      case 'rename':
        hierarchyChanged ||= updated.kind === 'folder' && updated.title !== c.name;
        updated.title = c.name;
        break;
      case 'favorite':
        updated.pinned = c.favorite;
        break;
      case 'trash':
        hierarchyChanged = true;
        updated.parent = 'trash';
        ownTrash.add(target);
        break;
      case 'restore':
        hierarchyChanged = true;
        ownTrash.delete(target);
        updated.parent = c.parent;
        break;
      case 'move':
        hierarchyChanged ||= updated.parent !== c.parent;
        updated.parent = c.parent;
        break;
    }
    docs.set(target, updated);
  }
  if (hierarchyChanged) refreshPaths(docs, ownTrash);
  return { docs, issues, uploads };
}
