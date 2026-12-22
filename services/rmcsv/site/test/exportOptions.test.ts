import assert from 'node:assert/strict';
import { after, test, type TestContext } from 'node:test';
import { createServer } from 'vite';
import type { Revision } from '../src/export/exportOptions';

const vite = await createServer({
  configFile: false,
  server: { middlewareMode: true, watch: null, ws: false },
  optimizeDeps: { noDiscovery: true },
});
after(() => vite.close());
const { fromURL, initial, scheduleURL } = (await vite.ssrLoadModule(
  '/src/export/exportOptions.ts',
)) as typeof import('../src/export/exportOptions');

const original = { order: 'old', ids: ['a', 'b', 'c'] };
const reordered = { order: 'new', ids: ['c', 'a', 'b'] };

function picker(t: TestContext) {
  const writes: string[] = [];
  let previous: Revision | undefined;
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const location = { hash: '#doc/book/export?mode=current&pages=1&order=old' };
  const history = {
    replaceState(_state: unknown, _title: string, hash: string) {
      writes.push(hash);
      location.hash = hash;
    },
  };
  Object.assign(globalThis, { window: { setTimeout, clearTimeout }, location, history });
  t.after(() => {
    for (const key of ['window', 'location', 'history']) Reflect.deleteProperty(globalThis, key);
  });
  return {
    writes,
    choose(text: string, revision = original) {
      return scheduleURL({ ...initial, mode: 'range', text }, revision, 1, 'book', (value) => {
        previous = value;
      });
    },
    refresh: (next = reordered, stable = true) => fromURL(next, previous, stable),
  };
}

for (const elapsed of [20, 120]) {
  test(`a refresh after ${elapsed}ms remaps the latest picks across the URL debounce`, (t) => {
    const panel = picker(t);
    panel.choose('2')();
    const unmount = panel.choose('2,3');
    t.mock.timers.tick(elapsed);
    unmount();
    t.mock.timers.tick(100);
    assert.equal(panel.writes.length, elapsed < 100 ? 0 : 1);
    assert.deepEqual(panel.refresh(), { ...initial, mode: 'range', text: '1,3' });
  });
}

test('missing pages require review until an explicit new pick, and unstable IDs never remap', (t) => {
  const panel = picker(t);
  panel.choose('2,3')();
  const removed = { order: 'removed', ids: ['b', 'a'] };
  assert.deepEqual(panel.refresh(removed), { ...initial, mode: 'range', text: '1', review: true });
  panel.choose('2', removed)();
  assert.deepEqual(panel.refresh(), { ...initial, mode: 'range', text: '2' });
  assert.deepEqual(panel.refresh(reordered, false), { ...initial, mode: 'range', text: '', review: true });
});

test('an explicit URL change supersedes any pending picker update', (t) => {
  const panel = picker(t);
  panel.choose('2,3');
  location.hash = '#doc/book/export?mode=range&pages=1&order=old';
  t.mock.timers.tick(120);
  assert.equal(panel.writes.length, 0);
  assert.deepEqual(panel.refresh(), { ...initial, mode: 'range', text: '2' });
});
