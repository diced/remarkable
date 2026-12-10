import { openObject, verifySignature } from '../protocol/crypto';
import type { Access } from '../protocol/types';
const domain = new TextEncoder().encode('rmcsv/v2/screen-frame\0');
export async function openScreenPacket(access: Access, data: Uint8Array<ArrayBuffer>) {
  if (data.length <= 140) throw Error('Invalid screen frame.');
  const header = new DataView(data.buffer, data.byteOffset, 16);
  const stamp = Number(header.getBigUint64(0)),
    epoch = Number(header.getBigUint64(8));
  const now = Date.now();
  if (!Number.isSafeInteger(stamp) || stamp <= now - 20_000 || stamp > now + 5_000 || epoch !== access.epoch)
    throw Error('Expired screen frame or incorrect device clock.');
  const ciphertext = data.subarray(80);
  const digest = await crypto.subtle.digest('SHA-256', ciphertext);
  const message = new Uint8Array(domain.length + 16 + 32);
  message.set(domain);
  message.set(data.subarray(0, 16), domain.length);
  message.set(new Uint8Array(digest), domain.length + 16);
  await verifySignature(access.vault, data.subarray(16, 80), message);
  return { stamp, plaintext: await openObject(access, 'screen-signal', ciphertext, epoch) };
}
