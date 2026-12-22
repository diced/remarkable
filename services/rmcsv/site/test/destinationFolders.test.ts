// Run from site with node --experimental-strip-types --test test/destinationFolders.test.ts.
import assert from 'node:assert/strict';
import test from 'node:test';
import { destinationFolders, destinationPage } from '../src/library/destinationFolders.ts';
import type { LibraryDocument } from '../src/library/types.ts';

function folder(id: string, parent = '', fields: Partial<LibraryDocument> = {}): LibraryDocument {
  return {
    id,
    title: id,
    parent,
    folder: parent,
    kind: 'folder',
    version: '1',
    trash: false,
    inheritedTrash: false,
    pinned: false,
    modified: null,
    ...fields,
  };
}

test('moving a folder excludes its subtree, trash, nonfolders and cyclic ancestry in any order', () => {
  const docs = [
    folder('sibling', 'root'),
    folder('other', 'sibling'),
    folder('great-grandchild', 'grandchild'),
    folder('grandchild', 'child'),
    folder('child', 'moved'),
    folder('moved', 'root'),
    folder('root'),
    folder('hidden', '', { trash: true }),
    folder('recycled', 'hidden', { trash: true, inheritedTrash: true }),
    folder('draft', '', { kind: 'notebook' }),
    folder('bad', 'loop'),
    folder('loop', 'bad'),
    folder('other-loop', 'bad'),
  ];
  for (const values of [docs, docs.slice().reverse()]) {
    const folders = destinationFolders(new Map(values.map((d) => [d.id, d])), 'moved');
    assert.deepEqual(folders.map((f) => f.id).sort(), ['', 'other', 'root', 'sibling']);
  }
});

test('large move and restore dialogs search all destinations and block stale or off-page selections', () => {
  const folders = Array.from({ length: 5001 }, (_, i) => ({
    id: String(i),
    path: i === 5000 ? 'Research / Café notes' : 'Folder ' + i,
  }));
  const first = destinationPage(folders, '', '0', null);
  assert.equal(first.start, 0);
  assert.ok(first.visible && first.choices.length < folders.length);
  const next = destinationPage(folders, '', '0', 1);
  assert.ok(!next.visible && !next.missing);
  assert.equal(next.start, first.choices.length);
  const previousParent = destinationPage(folders, '', '5000', null);
  assert.ok(previousParent.visible);
  assert.equal(previousParent.current, previousParent.last);
  const browse = Array.from(
    { length: first.last + 1 },
    (_, page) => destinationPage(folders, '', '0', page).choices,
  );
  assert.deepEqual(browse.flat(), folders);
  const query = 'cafe\u0301  Research';
  const filtered = destinationPage(folders, query, '0', null);
  assert.equal(filtered.total, 1);
  assert.equal(filtered.choices[0].id, '5000');
  assert.ok(filtered.missing && !filtered.visible);
  assert.ok(destinationPage(folders, query, '5000', null).visible);
  const afterSync = destinationPage(folders.slice(0, 2), '', '5000', previousParent.last);
  assert.ok(afterSync.missing && !afterSync.visible);
  assert.equal(afterSync.current, 0);
  assert.equal(destinationPage([], '', '', null).choices.length, 0);
});
