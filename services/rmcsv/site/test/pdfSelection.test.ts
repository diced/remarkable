import assert from 'node:assert/strict';
import { after, test } from 'node:test';
import { createServer } from 'vite';

const vite = await createServer({
  configFile: false,
  server: { middlewareMode: true, watch: null, ws: false },
  optimizeDeps: { noDiscovery: true },
});
after(() => vite.close());
const { editDraft, pickRange } = (await vite.ssrLoadModule(
  '/src/pdf-tools/editorModel.ts',
)) as typeof import('../src/pdf-tools/editorModel');
const { applyPageCommand } = (await vite.ssrLoadModule(
  '/src/pdf-tools/pageCommands.ts',
)) as typeof import('../src/pdf-tools/pageCommands');

function editor(selected = [6]) {
  let state: Parameters<typeof editDraft>[0] = {
    pages: [1, 2, 3, 4, 5, 6].map((key) => ({ key, source: 'book', page: key })),
    selection: { keys: new Set(selected), anchor: 6 },
    undo: [],
    redo: [],
  };
  let gesture: ReturnType<typeof pickRange> | null = null;
  return {
    shift(key: number) {
      const { pages, selection } = state;
      const index = pages.findIndex((p) => p.key === key);
      const from = pages.findIndex((p) => p.key === selection.anchor);
      gesture = pickRange(pages, selection.keys, index, from, gesture);
      state = editDraft(state, { type: 'select', selection: { keys: gesture.result, anchor: key } });
      return [...gesture.result].sort((a, b) => a - b);
    },
    edit(command: Parameters<typeof applyPageCommand>[2]) {
      const next = applyPageCommand(state.pages, state.selection, command, () => assert.fail());
      state = editDraft(state, { type: 'replace', ...next });
      return state.pages.map((p) => p.key);
    },
    undo() {
      state = editDraft(state, { type: 'undo' });
    },
  };
}

test('Keep selected resets the range and never restores deleted picks', () => {
  const draft = editor();
  assert.deepEqual(draft.shift(5), [5, 6]);
  assert.deepEqual(draft.edit({ type: 'keep' }), [5, 6]);
  assert.deepEqual(draft.shift(6), []);

  const subtract = editor([1, 2, 3, 4, 5, 6]);
  assert.deepEqual(subtract.shift(3), [1, 2]);
  assert.deepEqual(subtract.edit({ type: 'keep' }), [1, 2]);
  assert.deepEqual(subtract.shift(2), []);
});

test('Move and Undo use the anchor in the current page order', () => {
  const draft = editor();
  draft.shift(5);
  assert.deepEqual(draft.edit({ type: 'move', index: 0 }), [5, 6, 1, 2, 3, 4]);
  assert.deepEqual(draft.shift(1), [1, 5, 6]);
  draft.undo();
  assert.deepEqual(draft.shift(4), [4, 5, 6]);
});

test('Shift shrinks the same gesture and restarts after removing its anchor', () => {
  const draft = editor([1, 6]);
  assert.deepEqual(draft.shift(3), [1, 3, 4, 5, 6]);
  assert.deepEqual(draft.shift(5), [1, 5, 6]);
  assert.deepEqual(draft.edit({ type: 'remove' }), [2, 3, 4]);
  assert.deepEqual(draft.shift(3), [3, 4]);
});
