import { createIdentity } from './crypto';
import type { Access, Identity } from './types';

const utf8 = new TextEncoder();

// The vault key stays nonextractable. Only this domain-specific X25519 seed
// is exported, since existing readers grant HKDF deriveKey usage exclusively.
export async function mcpIdentity(access: Access): Promise<Identity> {
  const derived = await crypto.subtle.deriveKey(
    {
      name: 'HKDF',
      hash: 'SHA-256',
      salt: utf8.encode(access.vault),
      info: utf8.encode('rmcsv/v2/mcp-recipient'),
    },
    access.key,
    { name: 'AES-GCM', length: 256 },
    true,
    ['decrypt'],
  );
  const seed = new Uint8Array(await crypto.subtle.exportKey('raw', derived));
  try {
    const { pub, privateKey } = await createIdentity(seed);
    return { pub, privateKey };
  } finally {
    seed.fill(0);
  }
}

// The caller has already checked and removed the rmcsv-mcp-v1 prefix.
export async function openMcpUpload(
  access: Access,
  id: string,
  envelope: Uint8Array<ArrayBuffer>,
  preview: boolean,
) {
  const identity = await mcpIdentity(access);
  const raw = Uint8Array.from({ length: 32 }, (_, i) => parseInt(identity.pub.slice(2 * i, 2 * i + 2), 16));
  const publicKey = await crypto.subtle.importKey('raw', raw, 'X25519', true, []);
  const { Aes256Gcm, CipherSuite, DhkemX25519HkdfSha256, HkdfSha256 } = await import('@hpke/core');
  const suite = new CipherSuite({
    kem: new DhkemX25519HkdfSha256(),
    kdf: new HkdfSha256(),
    aead: new Aes256Gcm(),
  });
  const label = preview ? 'rmcsv/v2/mcp-upload-preview' : 'rmcsv/v2/mcp-upload';
  const info = utf8.encode(label + '\0' + access.vault + '\0' + id);
  return new Uint8Array(
    await suite.open(
      {
        recipientKey: { publicKey, privateKey: identity.privateKey },
        enc: envelope.slice(0, 32).buffer,
        info,
      },
      envelope.subarray(32),
    ),
  );
}
