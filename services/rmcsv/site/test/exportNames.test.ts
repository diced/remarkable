import assert from 'node:assert/strict';
import { after, test } from 'node:test';
import { setImmediate } from 'node:timers/promises';
import { PDFDocument } from 'pdf-lib';
import { createServer } from 'vite';
import type { Library, LibraryDocument } from '../src/library/types';

// Run the export hook through successive catalog updates. Keep its state
// and refs, mount once, and capture delivery instead of opening a browser.
const harness = '\0export-harness';
const vite = await createServer({
  configFile: false,
  ssr: { noExternal: ['react'] },
  server: { middlewareMode: true, watch: null, ws: false },
  optimizeDeps: { noDiscovery: true },
  plugins: [
    {
      name: 'headless-export',
      enforce: 'pre',
      resolveId(id, from) {
        if (
          from?.endsWith('/useDocumentExport.ts') &&
          ['react', '../render/pages', './useFileExport'].includes(id)
        )
          return harness;
      },
      load(id) {
        if (id === harness)
          return `
          const state = [];
          let index, mount = true;
          export function render(fn) { index = 0; const value = fn(); mount = false; return value; }
          export function useState(initial) {
            const i = index++;
            if (mount) state[i] = initial;
            return [state[i], v => state[i] = typeof v === 'function' ? v(state[i]) : v];
          }
          export const useRef = current => useState({current})[0];
          export const useEffect = fn => { if (mount) fn(); };
          export const useMemo = fn => fn();
          export const openDocument = async library => library.book;
          export const files = [], exportMessages = {downloaded: 'Downloaded'};
          export const useFileExport = () => ({
            exportFile: async (blob, filename) => { files.push({blob, filename}); return 'downloaded'; }
          });`;
      },
    },
  ],
});
after(() => vite.close());

test('same-revision renames refresh single files and ZIP members without changing the source', async (t) => {
  const { useDocumentExport } = (await vite.ssrLoadModule(
    '/src/export/useDocumentExport.ts',
  )) as typeof import('../src/export/useDocumentExport');
  const { render, files } = (await vite.ssrLoadModule(harness)) as {
    render<T>(fn: () => T): T;
    files: { blob: Blob; filename: string }[];
  };
  const pdf = await PDFDocument.create();
  pdf.addPage();
  pdf.addPage();
  const bytes = await pdf.save();
  const book = {
    pages: [
      { id: 'a', sourcePage: 0 },
      { id: 'b', sourcePage: 1 },
    ],
    originalPDF: async () => Uint8Array.from(bytes),
    renderArtwork: async () => ({ svg: '<svg/>', warnings: [], documentVisible: false }),
  };
  const sessionSignal = new AbortController().signal;
  const previous = Object.getOwnPropertyDescriptor(globalThis, 'location');
  Object.assign(globalThis, { location: { hash: '#doc/id/export?format=original-pdf' } });
  t.after(() => {
    if (previous) Object.defineProperty(globalThis, 'location', previous);
    else Reflect.deleteProperty(globalThis, 'location');
  });
  function panel(title: string, version = 'v1') {
    const doc = { id: 'id', title, version } as LibraryDocument;
    const library = {
      head: { vault: 'test' },
      docs: new Map([['id', doc]]),
      files: () => ['id.pdf'],
      book,
    } as unknown as Library;
    return render(() =>
      useDocumentExport({
        library,
        documentID: 'id',
        currentPage: 1,
        sessionSignal,
        requireCurrent: async () => {},
        remember: () => undefined,
      }),
    );
  }
  panel('Draft');
  await setImmediate();
  await panel('Reviewed').start();
  await panel('Approved.pdf').start();
  assert.deepEqual(
    files.map((f) => f.filename),
    ['Reviewed.pdf', 'Approved.pdf'],
  );
  assert.equal(files[0].blob, files[1].blob);

  panel('Approved.pdf').change({ format: 'zip', mode: 'all' });
  await panel('Approved.pdf').start();
  await panel('New / name').start();
  assert.equal(files[2].filename, 'Approved-pdf.zip');
  assert.equal(files[3].filename, 'New _ name-pdf.zip');
  const archive = await files[3].blob.text();
  assert.match(archive, /New _ name-p1\.pdf/);
  assert.match(archive, /New _ name-p2\.pdf/);
  assert.doesNotMatch(archive, /Approved-p/);

  panel('New / name').change({ format: 'svg', mode: 'range', text: '2' });
  await panel('Proof').start();
  await panel('Final').start();
  assert.equal(files[4].filename, 'Proof-p2.svg');
  assert.equal(files[5].filename, 'Final-p2.svg');
  assert.equal(files[4].blob, files[5].blob);

  panel('Final').change({ review: true });
  await panel('Renamed').start();
  assert.equal(files.length, 6, 'renaming must not bypass a required page review');
  assert.equal(panel('Unopened pages', 'v2').doc?.title, 'Draft');
});
