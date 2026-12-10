import { openObject, verifySignature } from '../protocol/crypto';
import { fetchRelay, readBytes, relayURL } from '../protocol/transport';
import type { Access } from '../protocol/types';
export type FrameResult = { kind: 'idle' | 'unchanged' } | { kind: 'frame'; png: Blob; stamp: number };
const domain = new TextEncoder().encode('rmcsv/v2/screen-frame\0');
export async function screenFrame(access: Access, after: number, signal?: AbortSignal): Promise<FrameResult> {
  if (!Number.isSafeInteger(after) || after < 0) throw Error('Invalid screen position.');
  const url = relayURL(access.url) + '/v2/vaults/' + access.vault + '/screen' + (after ? '/' + after : '');
  const response = await fetchRelay(url, access.readToken, {}, signal);
  if (response.status === 404) return { kind: 'idle' };
  if (response.status === 204) return { kind: 'unchanged' };
  if (!response.ok) throw Error('Screen share is unavailable.');
  const data = await readBytes(response, (8 << 20) + 8192);
  const { plaintext: png, stamp } = await openScreenPacket(access, data, 'screen', after);
  try {
    const view = new DataView(png.buffer, png.byteOffset, png.byteLength);
    if (
      png.length < 33 ||
      view.getUint32(0) !== 0x89504e47 ||
      view.getUint32(4) !== 0x0d0a1a0a ||
      view.getUint32(12) !== 0x49484452
    )
      throw Error('Invalid screen image.');
    const w = view.getUint32(16),
      h = view.getUint32(20);
    if (!w || !h || w > 16384 || h > 16384 || w * h > 16_000_000) throw Error('Invalid screen dimensions.');
    return { kind: 'frame', stamp, png: new Blob([png], { type: 'image/png' }) };
  } finally {
    png.fill(0);
  }
}

export async function openScreenPacket(
  access: Access,
  data: Uint8Array<ArrayBuffer>,
  kind: 'screen' | 'screen-signal',
  after = 0,
) {
  if (data.length <= 140) throw Error('Invalid screen frame.');
  const header = new DataView(data.buffer, data.byteOffset, 16);
  const stamp = Number(header.getBigUint64(0)),
    epoch = Number(header.getBigUint64(8));
  const now = Date.now();
  if (
    !Number.isSafeInteger(stamp) ||
    stamp <= after ||
    stamp <= now - 20_000 ||
    stamp > now + 5_000 ||
    epoch !== access.epoch
  )
    throw Error('Expired screen frame or incorrect device clock.');
  const ciphertext = data.subarray(80);
  const digest = await crypto.subtle.digest('SHA-256', ciphertext);
  const message = new Uint8Array(domain.length + 16 + 32);
  message.set(domain);
  message.set(data.subarray(0, 16), domain.length);
  message.set(new Uint8Array(digest), domain.length + 16);
  await verifySignature(access.vault, data.subarray(16, 80), message);
  return { stamp, plaintext: await openObject(access, kind, ciphertext, epoch) };
}
