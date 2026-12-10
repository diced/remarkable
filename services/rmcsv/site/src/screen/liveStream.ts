import { hex, relayURL, parseJSON, readBytes } from '../protocol/transport';
import type { Access } from '../protocol/types';
import { openScreenPacket } from './frames';

import { NativePeer, type NativeSignal } from './native/peer';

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
async function sendAnswer(
  access: Access,
  url: string,
  viewer: string,
  peer: string,
  description: string,
  signal: AbortSignal,
) {
  const text = new TextEncoder().encode(JSON.stringify({ viewer, peer, description }));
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
  receive: (data: Uint8Array<ArrayBuffer>) => Promise<void>,
  active: () => void,
): Promise<'idle' | 'snapshots' | 'unsupported' | 'ended'> {
  const challenge = crypto.getRandomValues(new Uint8Array(32));
  const url = relayURL(access.url) + '/v2/vaults/' + access.vault + '/screen/live/' + hex(challenge);
  const session = new AbortController();
  let rtc: NativePeer | undefined,
    peerID = '';
  const stop = AbortSignal.any([session.signal, signal]);
  // Only a fresh, tablet-signed packet can extend the display lease.
  let expires = setTimeout(() => session.abort(), 15_000);
  try {
    const response = await fetch(url, {
      signal: stop,
      credentials: 'omit',
      redirect: 'error',
      cache: 'no-store',
      referrerPolicy: 'no-referrer',
      headers: { Authorization: 'Bearer ' + access.readToken },
    });
    if (response.status === 404 || response.status === 403) return 'unsupported';
    if (response.status === 204) return 'idle';
    if (
      response.ok &&
      response.headers.get('Content-Type') === 'text/plain' &&
      new TextDecoder().decode(await readBytes(response, 8)) === 'snapshot'
    )
      return 'snapshots';
    if (
      !response.ok ||
      !response.body ||
      response.headers.get('Content-Type') !== 'application/vnd.rmcsv.screen-signaling'
    )
      throw Error('Screen stream unavailable.');
    active();
    let sequence = 1n;
    for await (const packet of packets(response.body, stop)) {
      const { stamp, plaintext } = await openScreenPacket(access, packet, 'screen-signal');
      try {
        const view = new DataView(plaintext.buffer, plaintext.byteOffset, plaintext.byteLength);
        if (
          plaintext.length < 40 ||
          !challenge.every((v, i) => v === plaintext[i]) ||
          view.getBigUint64(32) !== sequence++
        )
          throw Error('Interrupted live screen sequence.');
        clearTimeout(expires);
        expires = setTimeout(() => session.abort(), Math.max(0, stamp + 20_000 - Date.now()));
        if (plaintext.length === 40) continue;
        const msg = parseJSON(plaintext.subarray(40)) as NativeSignal;
        if (msg.type === 'ready') {
          if (rtc || typeof msg.peer !== 'string' || !/^[a-f0-9-]{36}$/.test(msg.peer))
            throw Error('Invalid WebRTC session.');
          peerID = msg.peer;
          rtc = new NativePeer(msg.iceServers || [], receive, (reason) => session.abort(reason));
        } else {
          if (!rtc) throw Error('Missing WebRTC session.');
          const answer = await rtc.signal(msg, stop);
          if (answer) await sendAnswer(access, url, hex(challenge), peerID, answer, stop);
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
    rtc?.close();
    session.abort();
  }
}
