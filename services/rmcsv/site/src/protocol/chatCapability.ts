import type { Access } from './types';

const utf8 = new TextEncoder();

// Derive only the permission granted to this connection. The reader's vault
// key remains nonextractable and never leaves the browser.
export async function chatCapability(
  access: Access,
  mode: 'catalog' | 'organize',
  connection: string,
  expires: number,
): Promise<Uint8Array<ArrayBuffer>> {
  const key = await crypto.subtle.deriveKey(
    {
      name: 'HKDF',
      hash: 'SHA-256',
      salt: utf8.encode(access.vault),
      info: utf8.encode(`rmcsv/v2/chatgpt/${mode}/${connection}/${expires}`),
    },
    access.key,
    { name: 'AES-GCM', length: 256 },
    true,
    ['decrypt'],
  );
  return new Uint8Array(await crypto.subtle.exportKey('raw', key));
}

// Authenticate the exact encrypted selection the tablet may keep up to date.
// The server receives the proof, never the key used to authorize refreshes.
export async function chatAutoProof(
  access: Access,
  mode: 'catalog' | 'organize',
  connection: string,
  expires: number,
  sealed: Uint8Array<ArrayBuffer>,
) {
  const key = await crypto.subtle.deriveKey(
    {
      name: 'HKDF',
      hash: 'SHA-256',
      salt: utf8.encode(access.vault),
      info: utf8.encode(`rmcsv/v2/chatgpt/auto/${mode}/${connection}/${expires}`),
    },
    access.key,
    { name: 'HMAC', hash: 'SHA-256', length: 256 },
    false,
    ['sign'],
  );
  return crypto.subtle.sign('HMAC', key, sealed);
}
