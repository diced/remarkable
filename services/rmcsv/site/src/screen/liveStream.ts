import type { ScreenPath, ScreenProgress, ScreenResult } from '../library/types';
import { hex, relayURL, parseJSON } from '../protocol/transport';
import type { Access } from '../protocol/types';
import { openScreenPacket } from './frames';

import { NativePeer, ScreenConnectionError, type NativeSignal } from './native/peer';

const maxPacket = (128 << 10) + 8192;

// HTTP chunks can split a length prefix or contain several signed packets.
// Read directly into one bounded allocation per packet.
async function* packets(body: ReadableStream<Uint8Array>, signal: AbortSignal) {
  const reader = body.getReader();
  let available: Uint8Array = new Uint8Array();
  async function read(target: Uint8Array) {
    for (let offset = 0; offset < target.length;) {
      if (!available.length) {
        const { done, value } = await reader.read();
        signal.throwIfAborted();
        if (done) {
          if (offset) throw Error('Incomplete screen stream.');
          return false;
        }
        available = value;
        continue;
      }
      const n = Math.min(target.length - offset, available.length);
      target.set(available.subarray(0, n), offset);
      available = available.subarray(n);
      offset += n;
    }
    return true;
  }
  try {
    const prefix = new Uint8Array(4),
      view = new DataView(prefix.buffer);
    while (await read(prefix)) {
      const length = view.getUint32(0);
      if (!length) continue;
      if (length < 140 || length > maxPacket) throw Error('Invalid live screen packet.');
      const packet = new Uint8Array(length);
      if (!(await read(packet))) throw Error('Screen stream ended mid-packet.');
      yield packet;
    }
  } finally {
    await reader.cancel().catch(() => {});
    reader.releaseLock();
  }
}

// Matches vault.Seal's HKDF + AES-GCM object encoding. The tablet checks both
// challenges before it passes the authenticated DTLS fingerprint to xochitl.
async function sendReply(
  access: Access,
  url: string,
  viewer: string,
  peer: string,
  reply: { description: string } | { mode: 'relay' },
  signal: AbortSignal,
) {
  const text = new TextEncoder().encode(JSON.stringify({ viewer, peer, ...reply }));
  if (text.length > 100 << 10) throw Error('Screen answer is too large.');
  const padded = new Uint8Array(Math.ceil((text.length + 4) / 4096) * 4096);
  new DataView(padded.buffer).setUint32(0, text.length);
  padded.set(text, 4);
  text.fill(0);
  const salt = crypto.getRandomValues(new Uint8Array(32));
  const iv = crypto.getRandomValues(new Uint8Array(12));
  try {
    const key = await crypto.subtle.deriveKey(
      { name: 'HKDF', hash: 'SHA-256', salt, info: new TextEncoder().encode('rmcsv/v2/screen-answer') },
      access.key,
      { name: 'AES-GCM', length: 256 },
      false,
      ['encrypt'],
    );
    const box = await crypto.subtle.encrypt({ name: 'AES-GCM', iv }, key, padded);
    const response = await fetch(url, {
      method: 'POST',
      body: new Blob([salt, iv, box]),
      signal,
      headers: { Authorization: 'Bearer ' + access.readToken, 'Content-Type': 'application/octet-stream' },
      cache: 'no-store',
      credentials: 'omit',
      referrerPolicy: 'no-referrer',
      redirect: 'error',
    });
    if (!response.ok) throw Error('The tablet could not receive the screen answer.');
  } finally {
    padded.fill(0);
  }
}
export async function openLiveScreen(
  access: Access,
  signal: AbortSignal,
  receive: (data: Uint8Array<ArrayBuffer>) => Promise<ScreenProgress | undefined>,
  active: (path: ScreenPath) => void,
): Promise<ScreenResult> {
  const challenge = crypto.getRandomValues(new Uint8Array(32));
  const viewer = hex(challenge);
  const url = relayURL(access.url) + '/v2/vaults/' + access.vault + '/screen/live/' + viewer;
  const session = new AbortController();
  const stop = AbortSignal.any([session.signal, signal]);
  // A relay fallback keeps the same stream but retires the direct offer.
  const direct = new AbortController();
  const directSignal = AbortSignal.any([stop, direct.signal]);
  let rtc: NativePeer | undefined;
  let peer = '',
    canRelay = false,
    relaying = false,
    visible = false;
  let displayTimer: ReturnType<typeof setTimeout> | undefined;
  const fail = (message: string) => session.abort(new ScreenConnectionError(message));
  let expires = setTimeout(() => fail('The screen service did not respond.'), 15_000);

  // Signaling can stay healthy even when an image stops halfway through.
  // A complete, static page has no deadline.
  function expectDisplay(ms: number) {
    clearTimeout(displayTimer);
    displayTimer = setTimeout(
      relaying ? () => fail('The tablet stopped sending display updates.') : useRelay,
      ms,
    );
  }
  async function draw(data: Uint8Array<ArrayBuffer>) {
    if (stop.aborted) return;
    const progress = await receive(data);
    if (stop.aborted || progress === undefined) return;
    if (progress === 'partial') {
      expectDisplay(4000);
    } else if (progress === 'live') {
      visible = true;
      if (displayTimer !== undefined) {
        clearTimeout(displayTimer);
        displayTimer = undefined;
      }
    } else if (visible) {
      visible = false;
      expectDisplay(8000);
    }
  }
  function useRelay() {
    if (stop.aborted || relaying) return;
    if (!peer) return fail('The tablet did not finish connecting to the screen service.');
    if (!canRelay)
      return fail('Direct connection failed. Update the tablet proxy to enable relayed Screen Share.');
    relaying = true;
    visible = false;
    direct.abort();
    rtc?.close(false);
    rtc = undefined;
    active('relay');
    expectDisplay(20_000);
    void sendReply(access, url, viewer, peer, { mode: 'relay' }, stop).catch(() => {
      if (!stop.aborted) fail('The tablet could not receive the relay request.');
    });
  }
  try {
    const response = await fetch(url, {
      signal: stop,
      credentials: 'omit',
      redirect: 'error',
      cache: 'no-store',
      referrerPolicy: 'no-referrer',
      headers: { Authorization: 'Bearer ' + access.readToken },
    });
    stop.throwIfAborted();
    if ([403, 404, 410].includes(response.status)) return 'unsupported';
    if (response.status === 204) return 'idle';
    if (response.status === 429) return 'busy';
    if (response.ok && response.headers.get('Content-Type')?.startsWith('text/plain')) return 'unsupported';
    if (
      !response.ok ||
      !response.body ||
      response.headers.get('Content-Type') !== 'application/vnd.rmcsv.screen-signaling'
    )
      throw new ScreenConnectionError('Screen Share is unavailable on the server.');
    active('direct');
    expectDisplay(9000);
    let sequence = 1n;
    for await (const packet of packets(response.body, stop)) {
      // A single fetch chunk may already hold several signaling messages.
      stop.throwIfAborted();
      const { stamp, plaintext } = await openScreenPacket(access, packet);
      try {
        stop.throwIfAborted();
        const view = new DataView(plaintext.buffer, plaintext.byteOffset, plaintext.byteLength);
        if (
          plaintext.length < 40 ||
          !challenge.every((v, i) => v === plaintext[i]) ||
          view.getBigUint64(32) !== sequence++
        )
          throw Error('Interrupted live screen sequence.');
        clearTimeout(expires);
        expires = setTimeout(
          () => fail('The tablet stopped responding.'),
          Math.max(0, stamp + 20_000 - Date.now()),
        );
        if (plaintext.length === 40) continue;
        if (plaintext[40] === 0) {
          if (!relaying || plaintext.length === 41) throw Error('Unexpected native display update.');
          await draw(plaintext.subarray(41));
          continue;
        }
        const msg = parseJSON(plaintext.subarray(40)) as NativeSignal;
        if (msg.type === 'ready') {
          if (peer || typeof msg.peer !== 'string' || !/^[a-f0-9-]{36}$/.test(msg.peer))
            throw Error('Invalid WebRTC session.');
          peer = msg.peer;
          canRelay = msg.nativeRelay === true;
          try {
            rtc = new NativePeer(msg.iceServers || [], draw, (error) => {
              if (stop.aborted || relaying) return;
              if (!visible || error instanceof ScreenConnectionError) useRelay();
              else session.abort(error);
            });
          } catch {
            useRelay();
          }
        } else if (!relaying) {
          if (!rtc) throw Error('Missing WebRTC session.');
          try {
            const answer = await rtc.signal(msg, directSignal);
            if (answer && !relaying)
              await sendReply(access, url, viewer, peer, { description: answer }, directSignal);
          } catch {
            stop.throwIfAborted();
            useRelay();
          }
        }
      } finally {
        plaintext.fill(0);
      }
    }
    return 'ended';
  } catch (error) {
    stop.throwIfAborted();
    throw error;
  } finally {
    clearTimeout(expires);
    clearTimeout(displayTimer);
    session.abort();
    // Only a viewer leaving Screen Share should send the native stop message.
    rtc?.close(signal.aborted);
  }
}
