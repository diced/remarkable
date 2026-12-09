import { useEffect, useState } from 'react';
import type { Library } from '../library/types';

export type Section = 'files' | 'favorites' | 'trash';
export interface Route {
  section: Section;
  folder: string;
  doc: string;
  hash: string;
  backHash: string;
  missing: boolean;
}

function navigationHash(url: string) {
  const hash = new URL(url).hash;
  return /^#(?:files|favorites|trash|doc)(?:\/|$)/.test(hash) ? hash : '#files';
}

function collection(hash: string, library: Library | null): Pick<Route, 'section' | 'folder'> {
  const [name, id] = hash.slice(1).split('/');
  const section = name === 'favorites' || name === 'trash' ? name : 'files';
  const entry = library?.docs.get(id);
  const folder =
    section !== 'favorites' && entry?.kind === 'folder' && entry.trash === (section === 'trash')
      ? entry.id
      : '';
  return { section, folder };
}

// Document links preserve the collection the reader came from, including nested
// folders and Favorites. Direct document links return to the Library root.
export function useRoute(library: Library | null): Route {
  const [{ hash, previous }, setLocation] = useState(() => ({
    hash: navigationHash(window.location.href),
    previous: '#files',
  }));
  useEffect(() => {
    function navigate(event: HashChangeEvent) {
      const from = navigationHash(event.oldURL);
      const to = navigationHash(event.newURL);
      setLocation((current) => ({ hash: to, previous: from.startsWith('#doc/') ? current.previous : from }));
    }
    window.addEventListener('hashchange', navigate);
    return () => window.removeEventListener('hashchange', navigate);
  }, []);
  const [name, id] = hash.slice(1).split('/');
  const entry = name === 'doc' ? library?.docs.get(id) : undefined;
  const doc = entry && entry.kind !== 'folder' ? entry.id : '';
  const { section, folder } = collection(doc ? previous : hash, library);
  const backHash = '#' + section + (folder ? '/' + folder : '');
  return { section, folder, doc, hash, backHash, missing: Boolean(library && name === 'doc' && !entry) };
}
