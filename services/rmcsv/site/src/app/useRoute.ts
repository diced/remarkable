import { useEffect, useState, type RefObject } from 'react';
import type { Library } from '../library/types';

export const sectionTitles = { files: 'Library', favorites: 'Favorites', trash: 'Trash' };
export type Section = keyof typeof sectionTitles;
export interface Route {
  section: Section;
  folder: string;
  doc: string;
  screen: boolean;
  panel: 'reader' | 'export' | 'tools';
  page: number;
  sheet: string | null;
  collection: boolean;
  hash: string;
  backHash: string;
  missing: boolean;
}

export function viewTitle(route: Route, library: Library) {
  if (route.screen) return 'Screen Share';
  if (route.missing) return 'Document unavailable';
  const title = library.docs.get(route.doc)?.title;
  if (title) {
    if (route.panel === 'tools') return 'PDF tools · ' + title;
    if (route.panel === 'export') return 'Export · ' + title;
    return title;
  }
  return library.docs.get(route.folder)?.title || sectionTitles[route.section];
}

function navigationHash(url: string) {
  const hash = new URL(url).hash;
  return /^#(?:files|favorites|trash|doc|screen)(?:\/|$)/.test(hash) ? hash : '#files';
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

export function confirmLeave(warning: RefObject<string>) {
  if (warning.current && !window.confirm(warning.current)) return false;
  warning.current = '';
  return true;
}

// Document links preserve the collection the reader came from, including nested
// folders and Favorites. Direct document links return to the Library root.
export function useRoute(library: Library | null, leaveWarning: RefObject<string>): Route {
  const [{ hash, previous }, setLocation] = useState(() => ({
    hash: navigationHash(window.location.href),
    previous: '#files',
  }));
  useEffect(() => {
    function navigate(event: HashChangeEvent) {
      const from = navigationHash(event.oldURL);
      const to = navigationHash(event.newURL);
      if (leaveWarning.current) {
        // Both panels share the same draft. Other routes unmount it.
        const [, id] = from.split('/');
        const [section, target, panel] = to.split('?')[0].split('/');
        const stays = section === '#doc' && id === target && (panel === 'tools' || panel === 'export');
        if (!stays && !confirmLeave(leaveWarning)) {
          // Browser Back already moved the URL. Restore it without rebuilding the editor.
          window.history.pushState(null, '', event.oldURL);
          return;
        }
      }
      setLocation((current) => ({
        hash: to,
        previous: from.startsWith('#doc/') || from === '#screen' ? current.previous : from,
      }));
    }
    window.addEventListener('hashchange', navigate);
    return () => window.removeEventListener('hashchange', navigate);
  }, [leaveWarning]);
  const [pathname, query] = hash.slice(1).split('?');
  const [name, id, mode] = pathname.split('/');
  const params = new URLSearchParams(query);
  const page = Number(params.get('page'));
  const entry = name === 'doc' ? library?.docs.get(id) : undefined;
  const doc = entry && entry.kind !== 'folder' ? entry.id : '';
  const { section, folder } = collection(doc || name === 'screen' ? previous : hash, library);
  const panel = mode === 'tools' || mode === 'export' ? mode : 'reader';
  const backHash =
    doc && panel !== 'reader' && params.get('from') !== 'library'
      ? '#doc/' + doc
      : '#' + section + (folder ? '/' + folder : '');
  return {
    section,
    folder,
    doc,
    hash,
    backHash,
    screen: name === 'screen',
    panel,
    page: Number.isSafeInteger(page) && page > 0 ? page : 0,
    sheet: params.get('sheet'),
    collection: params.get('collection') === '1',
    missing: Boolean(library && name === 'doc' && !entry),
  };
}
