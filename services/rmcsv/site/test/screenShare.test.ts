// Exercise signaling with synthetic, already-opened packets. No browser or network.
import assert from 'node:assert/strict';
import { getEventListeners } from 'node:events';
import { after, test, type TestContext } from 'node:test';
import { createServer } from 'vite';
import type { Access } from '../src/protocol/types';

const vite = await createServer({
  configFile: false,
  server: { middlewareMode: true, watch: null, ws: false },
  optimizeDeps: { noDiscovery: true },
  plugins: [
    {
      name: 'synthetic-screen',
      enforce: 'pre',
      resolveId: (id, from) =>
        id === './frames' && from?.endsWith('/liveStream.ts') ? '\0packets' : undefined,
      load: (id) =>
        id === '\0packets'
          ? 'export const openScreenPacket = (access, data) => access.open(data[0]);'
          : undefined,
    },
  ],
});
after(() => vite.close());
const { openLiveScreen } = (await vite.ssrLoadModule(
  '/src/screen/liveStream.ts',
)) as typeof import('../src/screen/liveStream');

async function share(t: TestContext, mode: 'opening' | 'offer' | 'fallback' | 'direct') {
  const viewer = new AbortController();
  const events: string[] = [];
  const frames = [
    JSON.stringify({ type: 'ready', peer: '11111111-1111-1111-1111-111111111111', nativeRelay: true }),
    JSON.stringify({ type: 'offer', sdp: 'offer' }),
    Uint8Array.of(0, 100, 0, 1, 0, 1),
  ];
  const packet = (index: number) => {
    const bytes = Buffer.alloc(204);
    bytes.writeUInt32BE(200);
    bytes[4] = index;
    return bytes;
  };
  let challenge: Buffer;
  let body: ReadableStreamDefaultController<Uint8Array>;
  t.mock.method(globalThis, 'fetch', async (url: string, options: RequestInit) => {
    if (options.method === 'POST') {
      events.push('reply');
      if (mode === 'fallback') body.enqueue(packet(2));
      body.close();
      return new Response(null, { status: 204 });
    }
    challenge = Buffer.from(url.split('/').at(-1)!, 'hex');
    const stream = new ReadableStream<Uint8Array>({
      start(controller) {
        body = controller;
        controller.enqueue(Buffer.concat([packet(0), packet(1)]));
      },
    });
    return new Response(stream, { headers: { 'Content-Type': 'application/vnd.rmcsv.screen-signaling' } });
  });
  const access = {
    url: 'https://example.invalid',
    vault: 'synthetic',
    key: await crypto.subtle.importKey('raw', new Uint8Array(32), 'HKDF', false, ['deriveKey']),
    open(index: number) {
      events.push('packet ' + index);
      const sequence = Buffer.alloc(8);
      sequence.writeBigUInt64BE(BigInt(index + 1));
      const plaintext = Buffer.concat([challenge, sequence, Buffer.from(frames[index])]);
      if (mode === 'opening') viewer.abort();
      return { stamp: Date.now(), plaintext };
    },
  } as unknown as Access;

  class Peer extends EventTarget {
    connectionState = 'new';
    iceGatheringState = mode === 'fallback' ? 'gathering' : 'complete';
    localDescription = { sdp: 'answer' };
    onconnectionstatechange!: () => void;
    async setRemoteDescription() {
      events.push('offer');
      if (mode === 'offer') {
        queueMicrotask(() => viewer.abort());
        await new Promise(() => {});
      }
    }
    async createAnswer() {
      events.push('answer');
      return this.localDescription;
    }
    async setLocalDescription() {
      if (mode === 'fallback')
        setImmediate(() => {
          this.connectionState = 'failed';
          this.onconnectionstatechange();
        });
    }
    close() {
      assert.equal(getEventListeners(this, 'icegatheringstatechange').length, 0);
      events.push('closed');
    }
  }
  const previous = Object.getOwnPropertyDescriptor(globalThis, 'RTCPeerConnection');
  Object.assign(globalThis, { RTCPeerConnection: Peer });
  t.after(() => {
    if (previous) Object.defineProperty(globalThis, 'RTCPeerConnection', previous);
    else Reflect.deleteProperty(globalThis, 'RTCPeerConnection');
  });
  const result = openLiveScreen(
    access,
    viewer.signal,
    async () => {
      events.push('draw');
      return 'live';
    },
    (path) => events.push(path),
  );
  if (mode === 'opening' || mode === 'offer') await assert.rejects(result, { name: 'AbortError' });
  else assert.equal(await result, 'ended');
  return events;
}

test('leaving during packet verification skips the buffered offer', async (t) => {
  assert.deepEqual(await share(t, 'opening'), ['direct', 'packet 0']);
});

const offer = ['direct', 'packet 0', 'packet 1', 'offer'];

test('leaving releases a stalled remote description', { timeout: 2000 }, async (t) => {
  assert.deepEqual(await share(t, 'offer'), [...offer, 'closed']);
});

test('relay fallback releases the direct ICE wait and draws immediately', { timeout: 2000 }, async (t) => {
  assert.deepEqual(await share(t, 'fallback'), [
    ...offer,
    'answer',
    'closed',
    'relay',
    'reply',
    'packet 2',
    'draw',
  ]);
});

test('a direct connection still sends its answer once', async (t) => {
  assert.deepEqual(await share(t, 'direct'), [...offer, 'answer', 'reply', 'closed']);
});
