// Run from site/ with node --experimental-strip-types --test test/reader.test.ts.
// No listener, storage, network relay or real notebook is used.
import assert from 'node:assert/strict';
import { resolveObjectURL } from 'node:buffer';
import { createCipheriv, createHash, generateKeyPairSync, hkdfSync, randomBytes, sign } from 'node:crypto';
import { after, test, type TestContext } from 'node:test';
import { setImmediate } from 'node:timers/promises';
import { createCanvas, loadImage, Path2D } from '@napi-rs/canvas';
import { PDFDocument } from 'pdf-lib';
import type { PDFDocumentProxy } from 'pdfjs-dist';
import { createServer } from 'vite';
import type { Access, SignedHead } from '../src/protocol/types';
import type { Entry, FileEntry } from '../src/library/snapshotFiles';

const vite = await createServer({
  configFile: false,
  server: { middlewareMode: true, watch: null, ws: false },
  optimizeDeps: { noDiscovery: true },
  plugins: [
    {
      name: 'node-pdfjs',
      enforce: 'pre',
      resolveId: (id) => (id === './pdfData' ? '\0pdfjs' : undefined),
      load(id) {
        if (id === '\0pdfjs')
          return `import {getDocument} from 'pdfjs-dist/legacy/build/pdf.mjs';
            export let task;
            export const openPDFData = data => task = getDocument({data, useSystemFonts:false, verbosity:0});`;
      },
    },
  ],
});
after(() => vite.close());
const { readLibrary, releaseDocumentCache } = (await vite.ssrLoadModule(
  '/src/library/library.ts',
)) as typeof import('../src/library/library');
const { getChange, sendChange } = (await vite.ssrLoadModule(
  '/src/library/changes.ts',
)) as typeof import('../src/library/changes');
const { openDocument } = (await vite.ssrLoadModule(
  '/src/render/pages.ts',
)) as typeof import('../src/render/pages');
const { exportDocument } = (await vite.ssrLoadModule(
  '/src/export/documentExport.ts',
)) as typeof import('../src/export/documentExport');
const { PageScale, pendingPageFit } = (await vite.ssrLoadModule(
  '/src/viewer/pageLayout.ts',
)) as typeof import('../src/viewer/pageLayout');
const signal = new AbortController().signal;
const hash = (data: Buffer) => createHash('sha256').update(data).digest('hex');

async function snapshot(t: TestContext) {
  const { publicKey, privateKey } = generateKeyPairSync('ed25519');
  const vault = publicKey.export({ format: 'der', type: 'spki' }).subarray(-32).toString('hex');
  const id = crypto.randomUUID();
  const key = randomBytes(32);
  const objects = new Map<string, Buffer>();
  const files = new Map<string, FileEntry>();
  function seal(bytes: Buffer, kind = 'chunk') {
    const salt = randomBytes(32),
      iv = randomBytes(12);
    const derived = hkdfSync('sha256', key, salt, 'rmcsv/v2/' + kind, 32);
    const cipher = createCipheriv('aes-256-gcm', Buffer.from(derived), iv);
    const padded = Buffer.alloc(Math.ceil((4 + bytes.length) / 4096) * 4096);
    padded.writeUInt32BE(bytes.length);
    padded.set(bytes, 4);
    const data = Buffer.concat([salt, iv, cipher.update(padded), cipher.final(), cipher.getAuthTag()]);
    const address = hash(data);
    objects.set(address, data);
    return address;
  }
  function set(suffix: string, value: unknown) {
    const data = Buffer.isBuffer(value) ? value : Buffer.from(JSON.stringify(value));
    const chunks = [];
    for (let i = 0; i < data.length; i += 1 << 20) chunks.push(seal(data.subarray(i, i + (1 << 20))));
    const entry: FileEntry = { path: id + suffix, dir: false, chunks, hash: hash(data), size: data.length };
    files.set(suffix, entry);
    return entry;
  }
  let head: SignedHead,
    parent = '';
  function publish() {
    const entries: Entry[] = Array.from(files.values());
    for (const path of [id, id + '.thumbnails'])
      if (entries.some((entry) => entry.path.startsWith(path + '/'))) entries.push({ path, dir: true });
    entries.sort((a, b) => (a.path < b.path ? -1 : 1));
    const manifest = seal(Buffer.from(JSON.stringify({ version: 2, epoch: 1, entries })), 'manifest');
    const sequence = (head?.sequence ?? 0) + 1;
    const counter = Buffer.alloc(8);
    counter.writeBigUInt64BE(BigInt(sequence));
    const message = Buffer.concat([
      Buffer.from('rmcsv/v2/head\0'),
      Buffer.from(vault, 'hex'),
      counter,
      Buffer.from(parent, 'hex'),
      Buffer.from(manifest, 'hex'),
    ]);
    const signature = sign(null, message, privateKey);
    head = { sequence, parent, manifest, vault, signature: signature.toString('base64') };
    parent = hash(Buffer.concat([message, signature]));
    return head;
  }
  const meta = { type: 'DocumentType', visibleName: 'Reader test' };
  set('.metadata', meta);
  set('.content', { pages: ['a', 'b'] });
  const original = await PDFDocument.create();
  original.addPage([612, 792]);
  original.addPage([842, 595]);
  const pdf = Buffer.from(await original.save());
  set('.pdf', pdf);
  const access: Access = {
    vault,
    epoch: 1,
    readToken: 'local',
    url: 'https://reader.invalid',
    keyFingerprint: hash(key),
    key: await crypto.subtle.importKey('raw', key, 'HKDF', false, ['deriveKey']),
    checkpoint: publish(),
  };
  const calls: string[] = [];
  const relay = {
    async read(address: string, _signal: AbortSignal) {
      return new Response(Uint8Array.from(Buffer.concat(address.split(',').map((id) => objects.get(id)!))));
    },
  };
  t.mock.method(globalThis, 'fetch', async (url: string, options: RequestInit) => {
    assert(url.startsWith(access.url + '/v2/vaults/' + vault + '/'));
    if (url.endsWith('/head')) return new Response(JSON.stringify(head));
    if (url.endsWith('/index')) return new Response('[]');
    const address = url.split('/').at(-1)!;
    calls.push(address);
    return relay.read(address, options.signal!);
  });
  async function library(owner = access) {
    const library = await readLibrary(owner);
    owner.checkpoint = library.head;
    calls.length = 0;
    return library;
  }
  return { access, calls, id, library, meta, pdf, publish, relay, set };
}

test('canceling an upload during a file read clears the buffer and skips encryption and PUT', async (t) => {
  const { access, calls } = await snapshot(t);
  const controller = new AbortController();
  const file = new Blob([new Uint8Array(64 << 10).fill(19)]);
  const read = Blob.prototype.arrayBuffer;
  let plain: Uint8Array | undefined;
  t.mock.method(Blob.prototype, 'arrayBuffer', async function (this: Blob) {
    const buffer = await read.call(this);
    if (this.size >= file.size) {
      plain = new Uint8Array(buffer);
      controller.abort();
    }
    return buffer;
  });
  const encrypt = t.mock.method(crypto.subtle, 'encrypt');
  const change = { action: 'upload', name: 'Book', format: 'epub', parent: '' } as const;
  await assert.rejects(
    sendChange(access, access.checkpoint.signature, change, file, [], controller.signal, () => {}),
    { name: 'AbortError' },
  );
  assert(plain && plain.every((byte) => byte === 0));
  assert(!encrypt.mock.calls.some(({ arguments: args }) => args[2].byteLength >= file.size));
  assert.deepEqual(calls, []);
});

test('the encrypted upload and its separate preview still round-trip through the reader', async (t) => {
  const { access, pdf } = await snapshot(t);
  let body: Blob | undefined;
  let preview: string | undefined;
  t.mock.method(globalThis, 'fetch', async (_url: string, options: RequestInit) => {
    if (options.method === 'PUT') {
      assert(options.body instanceof Blob);
      body = options.body;
      preview = new Headers(options.headers).get('X-Rmcsv-Change-Preview') ?? undefined;
      return new Response(null, { status: 204 });
    }
    return new Response(body);
  });
  const change = { action: 'upload', name: 'Marked', format: 'pdf', parent: '' } as const;
  const file = new Blob([Uint8Array.from(pdf)]);
  const saved = await sendChange(access, access.checkpoint.signature, change, file, [], signal, () => {});
  assert(body && preview);
  const item = { id: saved.id, preview };
  const stub = await getChange(access, item, false, signal);
  assert.deepEqual(stub?.entry, saved);
  assert.equal(stub?.file, undefined);
  const opened = await getChange(access, item, true, signal);
  assert.deepEqual(opened?.entry, saved);
  assert(opened?.file);
  assert.deepEqual(Buffer.from(await opened.file.arrayBuffer()), pdf);
});

test('signed reads share ciphertext only within one grant and return independent verified buffers', async (t) => {
  const { access, calls, id, library, meta, pdf, publish, set } = await snapshot(t);
  const first = await library();
  const read = (lib = first) => lib.readFile(id, id + '.pdf');
  const [a, b] = await Promise.all([read(), read()]);
  assert.equal(calls.length, 1);
  a.fill(0);
  assert.deepEqual(Buffer.from(b), pdf);
  await assert.rejects(first.readFile(id, id + '.pdf', 1));
  await assert.rejects(first.readFile('other', id + '.pdf'));
  set('.metadata', { ...meta, pinned: true });
  publish();
  const refreshed = await library();
  assert.equal(refreshed.docs.get(id)!.pinned, true);
  assert.deepEqual(Buffer.from(await read(refreshed)), pdf);
  assert.equal(calls.length, 0);
  const separate = await library({ ...access });
  assert.deepEqual(Buffer.from(await read(separate)), pdf);
  assert.equal(calls.length, 1);
  const replacement = Buffer.from('replacement');
  set('.pdf', replacement);
  publish();
  assert.deepEqual(Buffer.from(await read(await library())), replacement);
  assert.equal(calls.length, 1);
  releaseDocumentCache(access);
  await assert.rejects(read(first), { name: 'AbortError' });
  await assert.rejects(read(refreshed), { name: 'AbortError' });
  assert.deepEqual(Buffer.from(await read(separate)), pdf);
});

test('scene batches read only the selection, reuse verified ciphertext and skip large files', async (t) => {
  const { access, calls, id, library, publish, set } = await snapshot(t);
  const files = Array.from({ length: 21 }, (_, i) => set('/s' + i + '.rm', Buffer.alloc(9000, i)));
  const large = set('/big.rm', Buffer.alloc(65_536, 123));
  publish();
  const lib = await library();
  const reader = lib.sceneReader!(id);
  const selected = files.slice(2, 20).reverse();
  const paths = selected.map((row) => row.path);
  await assert.rejects(reader.prepare([paths[0], 'foreign/book.rm'], signal), /outside/);
  assert.equal(calls.length, 0);
  await reader.prepare([...paths, large.path], signal);
  assert.deepEqual(calls, [
    selected
      .slice(0, 16)
      .map((row) => row.chunks[0])
      .join(','),
  ]);
  for (const path of paths.slice(0, 16)) {
    const bytes = await reader.read(path, signal);
    assert.equal(hash(Buffer.from(bytes)), selected.find((f) => f.path === path)!.hash);
    bytes.fill(0);
  }
  assert.equal(calls.length, 1);
  await reader.prepare([...paths.slice(10), large.path], signal);
  assert.deepEqual(
    calls[1],
    selected
      .slice(16)
      .map((row) => row.chunks[0])
      .join(','),
  );
  assert.equal((await reader.read(large.path, signal)).length, large.size);
  assert.equal(calls[2], large.chunks[0]);
  assert.equal(hash(Buffer.from(await lib.readFile(id, paths[0]))), selected[0].hash);
  assert.equal(calls.length, 3);
  releaseDocumentCache(access);
  await assert.rejects(reader.read(paths[16], signal), { name: 'AbortError' });
});

test('oversized scenes skip prefetch and export together using verified tablet previews', async (t) => {
  const { calls, id, library, publish, set } = await snapshot(t);
  const oversized = ['a', 'b'].map((name, i) => {
    const preview = createCanvas(192, 48 + 16 * i);
    preview.getContext('2d').fillRect(5, 5, 40, 10);
    set('.thumbnails/' + name + '.png', preview.toBuffer('image/png'));
    return set('/' + name + '.rm', Buffer.alloc((8 << 20) + 1, i));
  });
  const small = ['c', 'd'].map((name) => set('/' + name + '.rm', Buffer.from(name)));
  publish();
  const lib = await library();
  const reader = lib.sceneReader!(id);
  await reader.prepare(
    [...oversized, ...small].map((entry) => entry.path),
    signal,
  );
  for (const entry of oversized) await assert.rejects(reader.read(entry.path, signal), /too large/);
  assert.deepEqual(calls, [small.map((entry) => entry.chunks[0]).join(',')]);

  // Browser image decoding uses a blob URL. Feed those same bytes to the offline decoder.
  class Preview {
    constructor() {
      const canvas = createCanvas(1, 1);
      return Object.assign(canvas, {
        src: '',
        async decode() {
          const image = await loadImage(Buffer.from(await resolveObjectURL(this.src)!.arrayBuffer()));
          canvas.width = image.width;
          canvas.height = image.height;
          canvas.getContext('2d').drawImage(image, 0, 0);
        },
      });
    }
  }
  Object.assign(globalThis, { document: { createElement: () => createCanvas(1, 1) }, Image: Preview });
  t.after(() => {
    Reflect.deleteProperty(globalThis, 'document');
    Reflect.deleteProperty(globalThis, 'Image');
  });
  const doc = lib.docs.get(id)!;
  const book = await openDocument(lib, doc, signal);
  t.after(() => book.close());
  const result = await exportDocument(lib, doc, book, 'pdf', [1, 2], signal);
  assert(result.warnings.some((message) => message.includes('saved tablet preview')));
  const pdf = await PDFDocument.load(await result.blob.arrayBuffer());
  assert.deepEqual(
    pdf.getPages().map((page) => page.getHeight()),
    [48, 64],
  );
});

test('two exports and an individual reader can share a batch when one export stops', async (t) => {
  const { calls, id, library, publish, relay, set } = await snapshot(t);
  const a = set('/a.rm', Buffer.from('A')),
    b = set('/b.rm', Buffer.from('B'));
  publish();
  const lib = await library();
  const first = lib.sceneReader!(id),
    second = lib.sceneReader!(id);
  const stop = new AbortController();
  const read = relay.read;
  let canceled = 0;
  relay.read = async (address, signal) => {
    await setImmediate();
    if (signal.aborted) canceled++;
    return read(address, signal);
  };
  const interrupted = first.prepare([a.path, b.path], stop.signal);
  const kept = second.prepare([b.path, a.path], signal);
  const one = lib.readFile(id, b.path);
  stop.abort();
  await assert.rejects(interrupted, { name: 'AbortError' });
  await kept;
  assert.equal(Buffer.from(await one).toString(), 'B');
  assert.equal(Buffer.from(await second.read(a.path, signal)).toString(), 'A');
  assert.equal(canceled, 0);
  assert.deepEqual(calls, [a.chunks[0] + ',' + b.chunks[0]]);
});

test('a failed shared read cancels the rest of its export batch and allows an immediate retry', async (t) => {
  const { id, library, publish, relay, set } = await snapshot(t);
  const paths = ['a', 'b', 'c'].map((key) => set('/' + key + '.rm', Buffer.from(key)).path);
  publish();
  const lib = await library();
  const reader = lib.sceneReader!(id);
  const read = relay.read;
  let batch!: AbortSignal;
  relay.read = async (url, signal) => {
    if (!url.includes(',')) return new Response(null, { status: 500 });
    batch = signal;
    await setImmediate();
    return read(url, signal);
  };
  const single = lib.readFile(id, paths[0]);
  const multi = reader.prepare(paths, signal);
  await Promise.all([assert.rejects(single, /could not supply/), assert.rejects(multi, /could not supply/)]);
  assert(batch.aborted);
  relay.read = read;
  await reader.prepare(paths, signal);
  assert.equal(Buffer.from(await reader.read(paths[1], signal)).toString(), 'b');
});

test('a failed or canceled batch cannot seed the cache and a damaged slice is retried separately', async (t) => {
  const { calls, id, library, publish, relay, set } = await snapshot(t);
  const a = set('/a.rm', Buffer.from('A')),
    b = set('/b.rm', Buffer.from('B'));
  publish();
  const reader = (await library()).sceneReader!(id);
  const paths = [b.path, a.path];
  const read = relay.read;
  const stop = new AbortController();
  relay.read = async (url, signal) => {
    const response = await read(url, signal);
    stop.abort();
    return response;
  };
  await assert.rejects(reader.prepare(paths, stop.signal), { name: 'AbortError' });
  relay.read = async () => new Response(new Uint8Array(100));
  await assert.rejects(reader.prepare(paths, signal), /batch length/);
  relay.read = async (url, signal) => {
    const bytes = new Uint8Array(await (await read(url, signal)).arrayBuffer());
    bytes[0] ^= 1;
    return new Response(bytes);
  };
  await reader.prepare(paths, signal);
  await assert.rejects(reader.read(b.path, signal), /verification/);
  relay.read = read;
  assert.equal(Buffer.from(await reader.read(b.path, signal)).toString(), 'B');
  assert.equal(calls.at(-1), b.chunks[0]);
  assert.equal(Buffer.from(await reader.read(a.path, signal)).toString(), 'A');
  assert.equal(calls.length, 4);
});

test('an older relay can still open scenes one at a time after rejecting a batch', async (t) => {
  const { calls, id, library, publish, relay, set } = await snapshot(t);
  const files = ['a', 'b', 'c', 'd'].map((s) => set('/' + s + '.rm', Buffer.from(s)));
  publish();
  const reader = (await library()).sceneReader!(id);
  const read = relay.read;
  relay.read = (url, signal) =>
    url.includes(',') ? Promise.resolve(new Response(null, { status: 404 })) : read(url, signal);
  for (const window of [files.slice(0, 2), files.slice(2)]) {
    await reader.prepare(
      window.map((f) => f.path),
      signal,
    );
    for (const f of window) assert.equal(hash(Buffer.from(await reader.read(f.path, signal))), f.hash);
  }
  assert.equal(calls.length, 5);
});

test('reader evicts older ciphertext at its byte limit and keeps recently used files', async (t) => {
  const { calls, id, library, publish, set } = await snapshot(t);
  const files = Array.from({ length: 24 }, (_, i) => set('.part' + i, Buffer.alloc(1 << 20, i)));
  publish();
  const lib = await library();
  const read = (i: number) => lib.readFile(id, files[i].path);
  for (let i = 0; i < 23; i++) await read(i);
  await read(0);
  await read(23);
  await read(0);
  // Each encrypted object is slightly larger than its 1 MiB payload.
  assert.equal(calls.length, 24);
  await read(1);
  assert.equal(calls.length, 25);
});

test('a bad object or aggregate hash never commits ciphertext from a failed read', async (t) => {
  const { calls, id, library, publish, relay, set } = await snapshot(t);
  const file = set('.pdf', Buffer.alloc((1 << 20) + 12, 42));
  const correct = file.hash;
  file.hash = '0'.repeat(64);
  publish();
  const read = (lib: Awaited<ReturnType<typeof library>>) => lib.readFile(id, id + '.pdf');
  await assert.rejects(read(await library()), /checksum/);
  assert.equal(calls.length, 2);
  file.hash = correct;
  publish();
  const lib = await library();
  const prior = relay.read;
  relay.read = async () => new Response('corrupt');
  await assert.rejects(read(lib), /verification/);
  assert.equal(calls.length, 2);
  relay.read = prior;
  calls.length = 0;
  assert.equal((await read(lib)).length, file.size);
  assert.equal(calls.length, 2);
  file.hash = '0'.repeat(64);
  publish();
  await assert.rejects(read(await library()), /checksum/);
  assert.equal(calls.length, 0);
});

test('leaving cancels only the last waiting reader and sign-out stops outstanding transfers', async (t) => {
  const { access, calls, id, library, relay } = await snapshot(t);
  const lib = await library();
  const pending = (stop?: AbortController) => lib.readFile(id, id + '.pdf', undefined, stop?.signal);
  const original = relay.read;
  let request!: AbortSignal, finish!: () => void;
  relay.read = (address, s) =>
    new Promise((resolve, reject) => {
      request = s;
      s.addEventListener('abort', () => reject(s.reason), { once: true });
      finish = () => resolve(original(address, s));
    });
  const last = new AbortController();
  const alone = pending(last);
  last.abort();
  await assert.rejects(alone, { name: 'AbortError' });
  assert(request.aborted);
  const one = new AbortController();
  const left = pending(one),
    right = pending();
  one.abort();
  await assert.rejects(left, { name: 'AbortError' });
  assert(!request.aborted);
  finish();
  await right;
  assert(!request.aborted);
  assert.equal(calls.length, 2);
  const open = lib.readFile(id, id + '.content');
  releaseDocumentCache(access);
  await assert.rejects(open, { name: 'AbortError' });
  assert(request.aborted);
});

test('all-native inserts skip the original, tombstones stay empty and source export still works', async (t) => {
  const { calls, id, library, pdf, publish, set } = await snapshot(t);
  const deleted = { id: 'old', redir: 0, deleted: { value: { author: 1 } } };
  const ink = { id: 'writing', redir: { value: -1 } };
  for (const pages of [[deleted], [deleted, ink]]) {
    set('.content', { cPages: { pages }, pages: ['obsolete'], pageCount: 2 });
    publish();
    const lib = await library();
    const doc = lib.docs.get(id)!;
    const book = await openDocument(lib, doc, signal);
    assert.equal(calls.length, 1);
    assert.equal(book.originalUnavailable, false);
    assert.equal(book.pages.length, pages.length - 1);
    if (book.pages.length) {
      const blank = await exportDocument(lib, doc, book, 'pdf', [1], signal);
      const output = await PDFDocument.load(await blank.blob.arrayBuffer());
      assert.deepEqual(output.getPage(0).getSize(), { width: 445, height: 594 });
      assert.equal(calls.length, 1);
      const result = await exportDocument(lib, doc, book, 'original-pdf', [], signal);
      assert.deepEqual(Buffer.from(await result.blob.arrayBuffer()), pdf);
      assert.equal(calls.length, 2);
    }
    book.close();
  }
});

test('unlisted PDFs use the true count, mixed inserts keep redirections and fit the first paint', async (t) => {
  const { id, library, publish, set } = await snapshot(t);
  Object.assign(globalThis, { document: { createElement: () => createCanvas(1, 1) } });
  t.after(() => {
    Reflect.deleteProperty(globalThis, 'document');
  });
  for (const pages of [
    [],
    [
      { id: 'insert', redir: -1 },
      { id: 'landscape', redir: 1 },
    ],
  ]) {
    set('.content', { cPages: { pages } });
    publish();
    const lib = await library();
    const book = await openDocument(lib, lib.docs.get(id)!, signal);
    assert.equal(book.pages.length, 2);
    assert.equal(book.pages[0].sourcePage, pages.length ? null : 0);
    assert.equal(book.pages[1].sourcePage, 1);
    const scale = new PageScale({ width: 1200, height: 860, gutter: 8 }, 'fit');
    const page = await book.render(1, 633, signal, { fitWidth: (size) => scale.size(size).width });
    assert.equal(page.canvas.width, 1184);
    const fixed = await book.render(1, 500, signal);
    assert.equal(fixed.canvas.width, 500);
    book.close();
  }
});

test('pending page paints track viewport changes until allocation and retain only matching resolutions', async (t) => {
  const { id, library } = await snapshot(t);
  const lib = await library();
  const book = await openDocument(lib, lib.docs.get(id)!, signal);
  Object.assign(globalThis, { document: { createElement: () => createCanvas(1, 1) } });
  t.after(() => {
    book.close();
    Reflect.deleteProperty(globalThis, 'document');
  });
  const view = { width: 390, height: 720, gutter: 8 };
  for (const zoom of ['fit', 'width', 1] as const) {
    const fit = pendingPageFit(new PageScale({ ...view, width: 320 }, zoom), 2);
    const pending = book.render(0, 640, signal, { fitWidth: fit.fitWidth });
    assert(fit.resize(new PageScale(view, zoom)));
    const painted = await pending;
    assert.equal(painted.canvas.width, zoom === 1 ? 1632 : 748);
    for (let i = 1; i <= 12; i++)
      assert(fit.resize(new PageScale({ ...view, height: view.height + i * 5 }, zoom)));
    assert.equal(fit.resize(new PageScale({ ...view, width: 420 }, zoom)), zoom === 1);
    assert.equal(fit.resize(new PageScale(view, 1.5)), false);
  }
  const fit = pendingPageFit(new PageScale(view, 'fit'), 2);
  assert.equal(fit.fitWidth({ width: 450, height: 1200 }), 528);
  assert.equal(fit.resize(new PageScale({ ...view, height: 730 }, 'fit')), false);
});

test('the viewer bounds decoded scans and lets simultaneous PDF renders finish', async (t) => {
  const { id, library, publish, set } = await snapshot(t);
  const pdf = await PDFDocument.create();
  const scan = createCanvas(128, 128);
  const ctx = scan.getContext('2d');
  for (const color of ['red', 'orange', 'blue', 'lime']) {
    ctx.fillStyle = color;
    ctx.fillRect(0, 0, 128, 128);
    pdf.addPage([128, 128]).drawImage(await pdf.embedPng(scan.toBuffer('image/png')));
  }
  set('.content', {});
  set('.pdf', Buffer.from(await pdf.save()));
  publish();
  const lib = await library();
  Object.assign(globalThis, { document: { createElement: () => createCanvas(1, 1) } });
  t.after(() => {
    Reflect.deleteProperty(globalThis, 'document');
  });
  const book = await openDocument(lib, lib.docs.get(id)!, signal);
  t.after(() => book.close());
  const source: PDFDocumentProxy = await (await vite.ssrLoadModule('\0pdfjs')).task.promise;
  const pages = await Promise.all([1, 2, 3, 4].map((n) => source.getPage(n)));
  const retained = () => pages.map((page) => [...page.objs].length > 0);
  const show = (i: number) => book.render(i, 128, signal, { fitWidth: () => 128 });
  await show(0);
  await show(1);
  await show(0);
  await show(2);
  assert.deepEqual(retained(), [true, false, true, false]);
  await book.thumbnail(3, signal);
  assert.deepEqual(retained(), [true, false, true, false]);

  // Keep one render paused while an independent render of the same page
  // releases its resources. PDF.js defers cleanup until both have finished.
  const page = pages[3];
  const canvas = createCanvas(128, 128);
  const active = page.render({
    canvas: canvas as unknown as HTMLCanvasElement,
    viewport: page.getViewport({ scale: 1 }),
  });
  const ready = Promise.withResolvers<() => void>();
  active.onContinue = (resume: () => void) => {
    active.onContinue = (next: () => void) => next();
    ready.resolve(resume);
  };
  const resume = await ready.promise;
  await book.render(3, 128, signal);
  assert(retained()[3]);
  resume();
  await active.promise;
  assert.deepEqual([...canvas.getContext('2d').getImageData(10, 10, 1, 1).data], [0, 255, 0, 255]);
  assert.deepEqual(retained(), [true, false, true, false]);
  const again = await show(1);
  assert.deepEqual([...again.canvas.getContext('2d')!.getImageData(10, 10, 1, 1).data], [255, 165, 0, 255]);
  assert.deepEqual(retained(), [false, true, true, false]);
});

test('thumbnails share one render per resolution and retry failures and fallback previews', async (t) => {
  const { id, library } = await snapshot(t);
  const lib = await library();
  const book = await openDocument(lib, lib.docs.get(id)!, signal);
  t.after(() => book.close());
  const attempts: number[] = [];
  let fallback = false;
  let fail = false;
  t.mock.method(book, 'render', async (_page: number, width: number, request: AbortSignal) => {
    attempts.push(width);
    await setImmediate();
    request.throwIfAborted();
    if (fail) throw Error('Unavailable');
    return { canvas: createCanvas(width, 128), preview: fallback, warnings: [] };
  });
  const stop = new AbortController();
  const first = book.thumbnail(0, stop.signal);
  const second = book.thumbnail(0, signal);
  stop.abort();
  await assert.rejects(first, { name: 'AbortError' });
  const blob = await second;
  assert.equal(blob, await book.thumbnail(0, signal));
  await assert.rejects(book.thumbnail(0, AbortSignal.abort()), { name: 'AbortError' });
  // Rail previews may come from the tablet. An explicit 128px grid tile still needs a render.
  assert.notEqual(blob, await book.thumbnail(0, signal, 128));
  const detail = await book.thumbnail(0, signal, 320);
  assert.equal(detail, await book.thumbnail(0, signal, 320));
  assert.deepEqual(attempts, [128, 128, 320]);
  fail = true;
  await assert.rejects(book.thumbnail(1, signal, 320), /Unavailable/);
  fail = false;
  fallback = true;
  const provisional = await book.thumbnail(1, signal, 320);
  fallback = false;
  assert.notEqual(provisional, await book.thumbnail(1, signal, 320));
  assert.deepEqual(attempts, [128, 128, 320, 320, 320, 320]);
  book.close();
  await assert.rejects(book.thumbnail(0, signal), { name: 'AbortError' });
});

test('the document thumbnail cache bounds encoded bytes and entries and cancels abandoned work', async () => {
  const { ThumbnailCache } = (await vite.ssrLoadModule(
    '/src/render/sceneCache.ts',
  )) as typeof import('../src/render/sceneCache');
  const life = new AbortController();
  const cache = new ThumbnailCache(life.signal);
  const put = (n: number, size = 1) =>
    cache.get(String(n), signal, async () => ({ blob: new Blob([new Uint8Array(size)]) }));
  for (let n = 0; n < 128; n++) await put(n);
  await put(0);
  await put(128);
  assert(cache.has('0') && !cache.has('1'));
  await put(129, 1 << 20);
  await put(130, 1 << 20);
  assert(!cache.has('128') && cache.has('129') && cache.has('130'));
  await put(131, (2 << 20) + 1);
  assert(!cache.has('131') && cache.has('129'));
  const stop = new AbortController();
  let work!: AbortSignal;
  const gate = Promise.withResolvers<{ blob: Blob }>();
  const pending = cache.get('late', stop.signal, (s) => {
    work = s;
    return gate.promise;
  });
  stop.abort();
  await assert.rejects(pending, { name: 'AbortError' });
  assert(work.aborted);
  gate.resolve({ blob: new Blob(['unused']) });
  await setImmediate();
  assert(!cache.has('late'));
  const encoding = Promise.withResolvers<{ blob: Blob }>();
  const closed = cache.get('encoding', signal, () => encoding.promise);
  life.abort();
  await assert.rejects(closed, { name: 'AbortError' });
  encoding.resolve({ blob: new Blob(['late pixels']) });
  await setImmediate();
  assert(!cache.has('encoding'));
  assert(!cache.has('130'));
  await assert.rejects(put(130), { name: 'AbortError' });
  const editor = new ThumbnailCache(signal, false);
  await editor.get('tile', signal, async () => ({ blob: new Blob(['data']) }));
  assert(!editor.has('tile'));
});

test('a temporary capture read failure preserves annotation status and retries on the next render', async () => {
  const { assembleNativeScene } = (await vite.ssrLoadModule(
    '/src/render/native.ts',
  )) as typeof import('../src/render/native');
  const { SceneCache } = (await vite.ssrLoadModule(
    '/src/render/sceneCache.ts',
  )) as typeof import('../src/render/sceneCache');
  const page = { id: 'a', scene: 'a.rm', thumbnail: null, template: '', sourcePage: null };
  const cache = new SceneCache(signal);
  const image = createCanvas(32, 32).toBuffer('image/png');
  let attempts = 0;
  const load = (signal: AbortSignal) =>
    assembleNativeScene(
      {
        images: ['capture.png'],
        drawing: '<use href="#asset-0"/>',
        offsetX: 0,
        offsetY: 0,
        width: 32,
        height: 32,
        baseHeight: 32,
        backgroundVisible: true,
        documentVisible: true,
        hasMarks: true,
        warnings: [],
        retryable: false,
      },
      { signal, loadImage: async () => (++attempts === 1 ? null : image) },
    );
  const partial = await cache.get(page, signal, load);
  assert(partial.retryable && partial.warnings.length);
  assert(cache.hasMarks(page) && !cache.has(page));
  const complete = await cache.get(page, signal, load);
  assert.match(complete.svg, /data:image\/png;base64/);
  assert(!complete.retryable);
  assert.equal(complete, await cache.get(page, signal, load));
  assert.equal(attempts, 2);
});

test('canceled decoder wakes hand the free slots to waiting pages without starting extra workers', async (t) => {
  const { createSceneDecoder } = await vite.ssrLoadModule('/src/render/nativeDecoder.ts');
  const active = new Map<number, () => void>();
  const started: number[] = [];
  let live = 0,
    peak = 0;
  class Worker {
    onmessage!: (event: unknown) => void;
    constructor() {
      peak = Math.max(peak, ++live);
    }
    postMessage({ bytes }: { bytes: Uint8Array }) {
      const page = bytes[0];
      started.push(page);
      active.set(page, () => {
        active.delete(page);
        this.onmessage({ data: { art: {} } });
      });
    }
    terminate() {
      live--;
    }
  }
  const old = Object.getOwnPropertyDescriptor(globalThis, 'Worker');
  Object.assign(globalThis, { Worker });
  const lifetime = new AbortController();
  const decode = createSceneDecoder(lifetime.signal);
  const stops = Array.from({ length: 6 }, () => new AbortController());
  const jobs = Promise.allSettled(
    stops.map((stop, i) => decode(Uint8Array.of(i + 1), { signal: stop.signal })),
  );
  t.after(async () => {
    lifetime.abort();
    await jobs;
    if (old) Object.defineProperty(globalThis, 'Worker', old);
    else Reflect.deleteProperty(globalThis, 'Worker');
  });
  await setImmediate();
  assert.deepEqual(started, [1, 2]);
  active.get(1)!();
  active.get(2)!();
  // Settle the worker requests, then the decoders. This abort runs after
  // both wake callbacks but before either resumed acquire takes its slot.
  queueMicrotask(() =>
    queueMicrotask(() => {
      stops[2].abort();
      stops[3].abort();
    }),
  );
  await setImmediate();
  assert.deepEqual(started, [1, 2, 5, 6]);
  assert.equal(peak, 2);
  active.get(5)!();
  active.get(6)!();
  assert.deepEqual(
    (await jobs).map((j) => j.status),
    ['fulfilled', 'fulfilled', 'rejected', 'rejected', 'fulfilled', 'fulfilled'],
  );
});

test('masked markers darken the actual source and erasing restores the translated backdrop', async (t) => {
  const { paintInk } = (await vite.ssrLoadModule(
    '/src/render/paintInk.ts',
  )) as typeof import('../src/render/paintInk');
  const previous = globalThis.Path2D;
  Object.assign(globalThis, { Path2D });
  t.after(() => {
    if (previous) globalThis.Path2D = previous;
    else Reflect.deleteProperty(globalThis, 'Path2D');
  });
  const canvas = createCanvas(460, 120);
  const ctx = canvas.getContext('2d');
  ctx.fillStyle = 'white';
  ctx.fillRect(0, 0, 460, 120);
  ctx.fillStyle = 'black';
  ctx.fillRect(60, 0, 10, 120);
  ctx.fillStyle = '#3593e0';
  ctx.fillRect(165, 0, 10, 120);
  const background = '<rect x="-1000" y="-1000" width="2000" height="2000" fill="white"/>';
  const defs =
    '<defs><mask id="a">' +
    background +
    '<polyline points="70,10 70,50 70,10" stroke-width="16"/></mask>' +
    '<mask id="b">' +
    background +
    '<polygon points="110,10 130,10 130,50 110,50"/></mask></defs>';
  const yellow = '<rect x="0" y="8" width="180" height="40" fill="#fefd60" style="mix-blend-mode:darken"/>';
  const line = '<polyline points="0,15 180,15" stroke="#304ae0" stroke-width="6"/>';
  const erase = (id: string, ink: string) => '<g mask="url(#' + id + ')">' + ink + '</g>';
  const draw = (ink: string, signal: AbortSignal) =>
    paintInk(
      ctx as unknown as CanvasRenderingContext2D,
      {
        width: 230 * 0.317180616,
        height: 60 * 0.317180616,
        documentVisible: true,
        sourceX: 0,
        sourceY: 0,
        warnings: [],
        svg: '',
        ink: '<svg width="230" height="60">' + defs + '<g transform="translate(15 0)">' + ink + '</g></svg>',
      },
      signal,
    );
  const sample = (x: number, y = 60) => [...ctx.getImageData(x, y, 1, 1).data].slice(0, 3);
  const ink = erase('b', erase('a', yellow) + line);
  await assert.rejects(draw(ink, AbortSignal.abort()), { name: 'AbortError' });
  assert.equal(await draw(ink, signal), true);
  assert.deepEqual(sample(65), [0, 0, 0]);
  assert.deepEqual(sample(110), [254, 253, 96]);
  assert.deepEqual(sample(170), [53, 147, 224]);
  assert.deepEqual(sample(170, 30), [48, 74, 224]);
  assert.deepEqual(sample(270, 30), [255, 255, 255]);
  assert.equal(ctx.globalCompositeOperation, 'source-over');
  assert.equal(ctx.getTransform().a, 1);
  // Independent groups require distinct backdrops. Detect overflow before
  // drawing, so that the SVG fallback has an untouched source.
  const nested = (inner: string) => erase('b', '<g>' + inner + '</g>');
  assert.equal(
    await draw(nested(nested(nested('<rect width="230" height="60" fill="red"/>'))), signal),
    false,
  );
  assert.deepEqual(sample(110), [254, 253, 96]);
});
