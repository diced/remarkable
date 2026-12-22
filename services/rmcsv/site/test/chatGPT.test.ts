// Run from site/ with node --experimental-strip-types --test test/chatGPT.test.ts
import assert from 'node:assert/strict';
import { createDecipheriv, createHash, createHmac, hkdfSync } from 'node:crypto';
import { after, test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { createServer } from 'vite';

// Load the reader's actual modules without opening a listener or using a real library.
const vite = await createServer({
  configFile: false,
  server: { middlewareMode: true, watch: null, ws: false },
  optimizeDeps: { noDiscovery: true },
  resolve: { alias: { '@': fileURLToPath(new URL('../src', import.meta.url)) } },
  esbuild: { jsx: 'automatic' },
  plugins: [
    {
      name: 'synthetic-pages',
      enforce: 'pre',
      resolveId(id) {
        if (id === '../render/pages') return '\0synthetic-pages';
      },
      load(id) {
        if (id === '\0synthetic-pages')
          return 'export const openDocument = (library, doc) => library.openDocument(doc)';
      },
    },
  ],
});
after(() => vite.close());
const { chatAutoProof } = await vite.ssrLoadModule('/src/protocol/chatCapability.ts');
const { prepareShare, readConnection, shareableDocuments, refreshPageChoices, checkShareUpdate } =
  await vite.ssrLoadModule('/src/auth/chatGPT.ts');
const { default: ChatGPTSharing } = await vite.ssrLoadModule('/src/auth/ChatGPTSharing.tsx');
const secret = Uint8Array.from({ length: 32 }, (_, i) => i);
const key = await crypto.subtle.importKey('raw', secret, 'HKDF', false, ['deriveKey']);
const vault = 'ab'.repeat(32);
const owner = { key, vault };
const connection = 'cd'.repeat(32);
const expires = 1777777777;

test('tablet and reader agree on the automatic refresh proof', async () => {
  const sealed = Uint8Array.from({ length: 64 }, (_, i) => 255 - i);
  const proof = await chatAutoProof(owner, 'catalog', connection, expires, sealed);
  assert.equal(
    Buffer.from(proof).toString('hex'),
    'b2b037d23085b3d97e232187cb3b7d42fb9d5885e3d14b1abbf7d105c028da82',
  );
});

const doc = {
  id: crypto.randomUUID(),
  kind: 'notebook',
  title: 'Journal',
  folder: '',
  parent: '',
  pinned: false,
  modified: null,
};
const docs = new Map([[doc.id, doc]]);
const library = {
  head: { signature: Buffer.alloc(64).toString('base64') },
  openDocument: () => ({
    pages: [{ id: 'other' }, { id: 'chosen' }],
    render: () => ({
      canvas: { toBlob: (callback: BlobCallback) => callback(new Blob(['jpeg'], { type: 'image/jpeg' })) },
    }),
    close() {},
  }),
};

test('automatic refresh requires explicit catalog access and defaults off on existing connections', () => {
  for (const mode of ['pdf', 'create', 'catalog', 'organize']) {
    for (const auto of [undefined, false, true]) {
      const status = readConnection({ connected: true, mode, connection, expires, auto });
      const html = renderToStaticMarkup(
        createElement(ChatGPTSharing, {
          session: { chatGPTDocuments: () => docs },
          connection: status,
          library,
          onClose() {},
        }),
      );
      const shared = mode === 'catalog' || mode === 'organize';
      assert.equal(html.includes('Refresh automatically when my tablet syncs'), shared);
      assert.equal(/<input[^>]+type="checkbox"[^>]+checked=""/.test(html), shared && auto === true);
      assert.equal(html.includes('All documents and pages'), shared);
      assert.equal(html.includes('Choose a document…'), shared);
    }
  }
});

test('all documents skips selection and discloses future page and original file access', () => {
  const status = readConnection({ connected: true, mode: 'catalog', connection, expires, all: true });
  assert.equal(status.auto, true);
  const html = renderToStaticMarkup(
    createElement(ChatGPTSharing, {
      session: { chatGPTDocuments: () => docs },
      connection: status,
      library,
      onClose() {},
    }),
  );
  assert(html.includes('all current and future'));
  assert(html.includes('original files and handwriting'));
  assert(html.includes('recognition text') && html.includes('export shared pages as PDFs'));
  assert(!html.includes('Choose a document…'));
  assert(!html.includes('Recheck shared files'));
});

test('rechecking a ready automatic share sends no catalog or approval and keeps the current copy', async () => {
  const settings = { connected: true, mode: 'catalog', connection, expires, canRecheck: true };
  for (const all of [false, true]) {
    const status = readConnection({ ...settings, all, inventoryPending: true });
    const html = renderToStaticMarkup(
      createElement(ChatGPTSharing, {
        session: { chatGPTDocuments: () => docs },
        connection: status,
        library,
        onClose() {},
      }),
    );
    assert.equal(html.includes('Recheck shared files'), all);
    assert.equal(html.includes('Waiting for the tablet to recheck shared files'), all);
    if (all) {
      const body = await prepareShare(
        owner,
        docs,
        { library, grant: status, selections: [], progress() {} },
        new AbortController().signal,
      );
      assert.deepEqual(body, { connection, recheck: true });
    }
  }
});

test('unchanged picks survive unrelated signed updates and render from the new snapshot', async () => {
  const chosen = { ...doc, version: 'aa'.repeat(32) };
  const row = { doc: chosen, pages: '2' };
  const current = { ...chosen };
  const signed = new Map([[current.id, current]]);
  const available = shareableDocuments(signed, signed);
  const selections = refreshPageChoices(available, [row]);
  assert.equal(selections[0].doc, current);
  assert.equal(selections[0].pages, '2');
  assert.equal(refreshPageChoices(available, selections)[0], selections[0]);
  const opened: unknown[] = [];
  const request = {
    library: {
      ...library,
      openDocument(value: unknown) {
        opened.push(value);
        return library.openDocument();
      },
    },
    grant: { mode: 'catalog', expires, connection, auto: false, all: false },
    selections,
    progress() {},
  };
  const signal = new AbortController().signal;
  await prepareShare(owner, available, request, signal);
  assert.equal(opened[0], current);
  await assert.rejects(prepareShare(owner, available, { ...request, selections: [row] }, signal), /changed/);
});

test('changed files, paths, Trash and pending edits still require reselecting the document', async () => {
  const unversioned = { doc, pages: '2' };
  assert.equal(refreshPageChoices(new Map([[doc.id, { ...doc }]]), [unversioned])[0], unversioned);
  const folder = { ...doc, id: crypto.randomUUID(), title: 'Class', kind: 'folder' };
  const chosen = { ...doc, version: 'aa'.repeat(32), folder: folder.title, parent: folder.id };
  for (const patch of [
    { version: 'bb'.repeat(32) },
    { folder: 'Archive / Class' },
    { parent: crypto.randomUUID() },
    { title: 'Edited' },
    { trash: true },
    { inheritedTrash: true },
    { kind: 'pdf' },
    { pending: true },
    { pendingParent: true },
  ]) {
    const current = { ...chosen, ...patch };
    const signed = new Map([
      [current.id, current],
      [folder.id, folder],
    ]);
    const visible = new Map(signed);
    if (patch.pending) visible.set(current.id, { ...current });
    if (patch.pendingParent) visible.set(folder.id, { ...folder });
    const available = shareableDocuments(signed, visible);
    const selections = refreshPageChoices(available, [{ doc: chosen, pages: '2' }]);
    assert.equal(selections[0].doc, chosen);
    const grant = { mode: 'catalog', expires, connection, auto: true, all: false };
    await assert.rejects(
      prepareShare(
        owner,
        available,
        { library, selections, grant, progress() {} },
        new AbortController().signal,
      ),
      /changed/,
    );
  }
});

test('a changed or expired connection explains how to recover if Manage ChatGPT disappears', () => {
  assert.equal(readConnection({ connected: false }), null);
  for (const recheck of [false, true]) {
    checkShareUpdate(204, recheck);
    assert.throws(() => checkShareUpdate(409, recheck), /expired.*Manage ChatGPT.*reconnect from ChatGPT/);
    assert.throws(() => checkShareUpdate(503, recheck), recheck ? /recheck/ : /catalog/);
  }
});

test('approval and replacement authorize the exact encrypted selection or full catalog', async () => {
  for (const approving of [false, true]) {
    for (const { auto, all } of [
      { auto: false, all: false },
      { auto: true, all: false },
      { auto: false, all: true },
    ]) {
      const grant = approving
        ? { mode: 'organize', days: 0, auto, all }
        : { mode: 'catalog', expires, connection, auto, all };
      const body = await prepareShare(
        owner,
        docs,
        {
          library: all
            ? {
                ...library,
                openDocument() {
                  throw Error('The browser should not render the entire library.');
                },
              }
            : library,
          grant,
          selections: [{ doc, pages: '2' }],
          progress() {},
        },
        new AbortController().signal,
      );
      const box = Buffer.from(body.snapshot, 'base64');
      const suffix = grant.mode + '/' + body.connection + '/' + (approving ? 0 : expires);
      const derive = (label: string) =>
        Buffer.from(hkdfSync('sha256', secret, vault, 'rmcsv/v2/chatgpt/' + label, 32));
      const capability = derive(suffix);
      if (approving) assert.equal(body.capability, capability.toString('hex'));
      else assert(!('capability' in body));
      assert.equal(body.all, all || undefined);
      if (auto || all) {
        assert.equal(
          body.autoProof,
          createHmac('sha256', derive('auto/' + suffix))
            .update(box)
            .digest('hex'),
        );
      } else assert(!('autoProof' in body));
      const aes = createHash('sha256').update('rmcsv/v2/chatgpt/snapshot-key').update(capability).digest();
      const decipher = createDecipheriv('aes-256-gcm', aes, box.subarray(0, 12));
      decipher.setAAD(Buffer.from('rmcsv/v2/chatgpt/snapshot/' + vault + '/' + body.connection));
      decipher.setAuthTag(box.subarray(-16));
      const plain = Buffer.concat([decipher.update(box.subarray(12, -16)), decipher.final()]);
      const snapshot = JSON.parse(plain.toString());
      assert.equal(snapshot.all, all || undefined);
      assert.deepEqual(
        snapshot.documents[0].pages,
        all
          ? undefined
          : [{ number: 2, jpeg: Buffer.from('jpeg').toString('base64'), ...(auto && { id: 'chosen' }) }],
      );
    }
  }
});
