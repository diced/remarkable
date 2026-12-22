import type { LibraryDocument } from './types';

export function destinationFolders(docs: ReadonlyMap<string, LibraryDocument>, excluded?: string) {
  // Siblings share their ancestry. Mark the current path as unavailable until
  // we reach a known parent, so a cyclic path can never enable a destination.
  const valid = new Map<string, boolean>();
  if (excluded) valid.set(excluded, false);
  function validFolder(folder: LibraryDocument) {
    if (folder.kind !== 'folder' || folder.trash) return false;
    if (!excluded) return true;
    const path: string[] = [];
    let current: LibraryDocument | undefined = folder;
    while (current && !valid.has(current.id)) {
      valid.set(current.id, false);
      path.push(current.id);
      current = docs.get(current.parent);
    }
    const allowed = !current || valid.get(current.id)!;
    if (allowed) for (const id of path) valid.set(id, true);
    return allowed;
  }
  const folders = Array.from(docs.values())
    .filter(validFolder)
    .map((d) => ({ id: d.id, path: [d.folder, d.title].filter(Boolean).join(' / ') }))
    .sort((a, b) => a.path.localeCompare(b.path));
  return [{ id: '', path: 'Library' }, ...folders];
}

// Removing thousands of native <option> elements on a keystroke can stall the
// browser. Search the complete list and mount only the current page of matches.
const pageSize = 200;

export function destinationPage(
  folders: ReturnType<typeof destinationFolders>,
  query: string,
  destination: string,
  page: number | null,
) {
  const words = query.trim().normalize().toLocaleLowerCase().split(/\s+/);
  const matches = words[0]
    ? folders.filter(({ path }) => {
        const label = path.normalize().toLocaleLowerCase();
        return words.every((word) => label.includes(word));
      })
    : folders;
  const index = matches.findIndex((folder) => folder.id === destination);
  const last = Math.max(0, Math.ceil(matches.length / pageSize) - 1);
  const current = Math.min(page ?? Math.floor(Math.max(0, index) / pageSize), last);
  const start = current * pageSize;
  return {
    choices: matches.slice(start, start + pageSize),
    total: matches.length,
    current,
    last,
    start,
    missing: index < 0,
    visible: index >= start && index < start + pageSize,
  };
}
