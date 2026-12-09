// Browser equivalents of internal/vault and internal/wire. The Go publisher
// produces all grants, objects and revisions. No endpoint private key is exported.

import type { Access, Grant, Identity, SignedHead, WrappedReaderKey } from './types';
import { isRecord, readSignedHead } from './types';
import { relayURL } from './transport';

const utf8 = new TextEncoder();
const text = new TextDecoder('utf-8', { fatal: true });
const maxPlaintext = 16 * 1024 * 1024;
const padding = 4096;
export function ciphertextSize(size: number) {
  return 32 + 12 + 16 + Math.ceil((size + 4) / padding) * padding;
}

function check(ok: unknown, message: string): asserts ok {
  if (!ok) throw new Error(message);
}

function fromID(id: unknown): Uint8Array<ArrayBuffer> {
  check(typeof id === 'string' && id.length === 64 && /^[0-9a-f]+$/.test(id), 'Invalid vault identifier');
  return Uint8Array.from({ length: 32 }, (_, index) => parseInt(id.slice(2 * index, 2 * index + 2), 16));
}

function hex(bytes: Uint8Array): string {
  return Array.from(bytes, (n) => n.toString(16).padStart(2, '0')).join('');
}

function fromBase64(s: unknown, min: number, max = min): Uint8Array<ArrayBuffer> {
  check(typeof s === 'string' && s.length <= 4 * Math.ceil(max / 3), 'Invalid encoded value');
  const binary = atob(s);
  check(btoa(binary) === s && binary.length >= min && binary.length <= max, 'Invalid encoded value');
  return Uint8Array.from(binary, (c) => c.charCodeAt(0));
}

function join(...parts: Uint8Array[]): Uint8Array<ArrayBuffer> {
  const result = new Uint8Array(parts.reduce((length, bytes) => length + bytes.length, 0));
  let offset = 0;
  for (const bytes of parts) {
    result.set(bytes, offset);
    offset += bytes.length;
  }
  return result;
}

function positiveInteger(n: unknown): n is number {
  return typeof n === 'number' && Number.isSafeInteger(n) && n > 0;
}

function uint64(n: number) {
  const bytes = new Uint8Array(8);
  new DataView(bytes.buffer).setBigUint64(0, BigInt(n), false);
  return bytes;
}

async function sha256(bytes: BufferSource) {
  return new Uint8Array(await crypto.subtle.digest('SHA-256', bytes));
}

export async function sha256Hex(bytes: BufferSource): Promise<string> {
  return hex(await sha256(bytes));
}

export async function verifySignature(vaultID: string, signature: BufferSource, message: BufferSource) {
  const publicKey = await crypto.subtle.importKey('raw', fromID(vaultID), 'Ed25519', false, ['verify']);
  check(await crypto.subtle.verify('Ed25519', publicKey, signature, message), 'Invalid tablet signature');
}

function readerKeyCipher(pub: string, iv: Uint8Array<ArrayBuffer>) {
  return { name: 'AES-GCM', iv, additionalData: utf8.encode('rmcsv/browser-identity/v1\0' + pub) };
}

// WebKit can persist a nonextractable AES key even when it cannot clone an X25519 key.
export async function createIdentity(seed?: Uint8Array<ArrayBuffer>) {
  check(globalThis.crypto?.subtle, 'Open the reader over HTTPS in a browser with Web Crypto support.');
  const scalar = seed ?? crypto.getRandomValues(new Uint8Array(32));
  // RFC 8410 PKCS#8 PrivateKeyInfo for id-X25519.
  const prefix = Uint8Array.of(0x30, 0x2e, 2, 1, 0, 0x30, 5, 6, 3, 0x2b, 0x65, 0x6e, 4, 0x22, 4, 0x20);
  const encoded = join(prefix, scalar);
  try {
    const privateKey = await crypto.subtle.importKey('pkcs8', encoded, 'X25519', false, ['deriveBits']);
    // X25519(privateKey, 9) gives the public key without exporting the private key.
    const basepoint = new Uint8Array(32);
    basepoint[0] = 9;
    const base = await crypto.subtle.importKey('raw', basepoint, 'X25519', false, []);
    const bits = await crypto.subtle.deriveBits({ name: 'X25519', public: base }, privateKey, 256);
    const pub = hex(new Uint8Array(bits));
    const wrappingKey = await crypto.subtle.generateKey({ name: 'AES-GCM', length: 256 }, false, [
      'encrypt',
      'decrypt',
      'unwrapKey',
    ]);
    const iv = crypto.getRandomValues(new Uint8Array(12));
    const ciphertext = await crypto.subtle.encrypt(readerKeyCipher(pub, iv), wrappingKey, encoded);
    return { pub, privateKey, local: { wrappingKey, wrappedKey: { iv, ciphertext } } };
  } finally {
    encoded.fill(0);
    if (!seed) scalar.fill(0);
  }
}

export async function restoreIdentity(
  pub: string,
  wrapped: WrappedReaderKey,
  wrappingKey: CryptoKey,
): Promise<Identity> {
  const privateKey = await crypto.subtle.unwrapKey(
    'pkcs8',
    wrapped.ciphertext,
    wrappingKey,
    readerKeyCipher(pub, wrapped.iv),
    'X25519',
    false,
    ['deriveBits'],
  );
  return { pub, privateKey };
}

// Verify the public head and return the address used in the next head's parent field.
export async function verifyHead(head: SignedHead, pinnedVault: string): Promise<string> {
  check(head && head.vault === pinnedVault && positiveInteger(head.sequence), 'Invalid tablet revision');
  check((head.sequence === 1) === (head.parent === ''), 'Invalid revision parent');
  const parent = head.sequence === 1 ? new Uint8Array() : fromID(head.parent);
  const message = join(
    utf8.encode('rmcsv/v2/head\0'),
    fromID(pinnedVault),
    uint64(head.sequence),
    parent,
    fromID(head.manifest),
  );
  const signature = fromBase64(head.signature, 64);
  await verifySignature(pinnedVault, signature, message);
  return sha256Hex(join(message, signature));
}

// The caller pins the tablet independently before opening the signed grant.
export async function openGrant(identity: Identity, grant: Grant, pinnedVault: string): Promise<Access> {
  check(
    grant && grant.vault === pinnedVault && grant.recipient === identity.pub,
    'This approval belongs to a different tablet or browser.',
  );
  const recipient = fromID(identity.pub);
  fromID(pinnedVault);
  const envelope = fromBase64(grant.ciphertext, 48, 65536);
  const info = utf8.encode('rmcsv/v2/reader-grant\0' + pinnedVault + identity.pub);
  await verifySignature(pinnedVault, fromBase64(grant.signature, 64), join(info, await sha256(envelope)));

  const publicKey = await crypto.subtle.importKey('raw', recipient, 'X25519', true, []);
  const recipientKey = { privateKey: identity.privateKey, publicKey };
  const { Aes256Gcm, CipherSuite, DhkemX25519HkdfSha256, HkdfSha256 } = await import('@hpke/core');
  const suite = new CipherSuite({
    kem: new DhkemX25519HkdfSha256(),
    kdf: new HkdfSha256(),
    aead: new Aes256Gcm(),
  });
  const plaintext = new Uint8Array(
    await suite.open(
      {
        recipientKey,
        enc: envelope.slice(0, 32).buffer,
        info,
      },
      envelope.subarray(32),
    ),
  );
  let data: unknown;
  try {
    data = JSON.parse(text.decode(plaintext));
  } finally {
    plaintext.fill(0);
  }
  check(
    isRecord(data) &&
      typeof data.readToken === 'string' &&
      data.vault === pinnedVault &&
      positiveInteger(data.epoch) &&
      data.checkpoint &&
      !data.grantFloor &&
      Object.keys(data.previousKeys ?? {}).length === 0,
    'Invalid tablet approval',
  );
  const url = relayURL(data.url);
  fromID(data.readToken);
  const checkpoint = readSignedHead(data.checkpoint);
  await verifyHead(checkpoint, pinnedVault);
  const keyBytes = fromBase64(data.key, 32);
  let key: CryptoKey, keyFingerprint: string;
  try {
    key = await crypto.subtle.importKey('raw', keyBytes, 'HKDF', false, ['deriveKey']);
    keyFingerprint = await sha256Hex(keyBytes);
  } finally {
    keyBytes.fill(0);
    delete data.key;
  }
  return {
    url,
    vault: pinnedVault,
    readToken: data.readToken,
    epoch: data.epoch,
    key,
    keyFingerprint,
    checkpoint,
  };
}

// Check the object's ciphertext address before calling. The manifest authenticates
// chunk order, file hashes and lengths. The object's key binds its type and epoch.
export async function openObject(
  access: Access,
  kind: 'manifest' | 'chunk' | 'screen',
  ciphertext: Uint8Array<ArrayBuffer> | ArrayBuffer,
  epoch = access.epoch,
): Promise<Uint8Array<ArrayBuffer>> {
  check(kind === 'manifest' || kind === 'chunk' || kind === 'screen', 'Unknown object type');
  check(positiveInteger(epoch), 'Invalid object epoch');
  const vaultKey = epoch === access.epoch ? access.key : access.previousKeys?.[epoch];
  check(vaultKey, 'This reader needs approval for that encryption key.');
  const bytes = ciphertext instanceof Uint8Array ? ciphertext : new Uint8Array(ciphertext);
  const paddedSize = bytes.length - 32 - 12 - 16;
  check(
    paddedSize >= padding && paddedSize <= maxPlaintext + padding && paddedSize % padding === 0,
    'Invalid encrypted object size',
  );
  const key = await crypto.subtle.deriveKey(
    {
      name: 'HKDF',
      hash: 'SHA-256',
      salt: bytes.subarray(0, 32),
      info: utf8.encode('rmcsv/v2/' + kind),
    },
    vaultKey,
    { name: 'AES-GCM', length: 256 },
    false,
    ['decrypt'],
  );
  const padded = new Uint8Array(
    await crypto.subtle.decrypt(
      {
        name: 'AES-GCM',
        iv: bytes.subarray(32, 44),
        tagLength: 128,
      },
      key,
      bytes.subarray(44),
    ),
  );
  const size = new DataView(padded.buffer).getUint32(0, false);
  check(
    size <= maxPlaintext && size + 4 <= paddedSize && paddedSize - size - 4 < padding,
    'Invalid decrypted object length',
  );
  return padded.subarray(4, size + 4);
}

// A portable identity belongs to whoever holds its generated sign-in key. Use
// a separate hash of the seed for relay authentication. The relay never gets the seed.
export async function portableIdentity(seedHex?: string) {
  check(globalThis.crypto?.subtle, 'Open the reader over HTTPS in a browser with Web Crypto support.');
  const seed = seedHex === undefined ? crypto.getRandomValues(new Uint8Array(32)) : fromID(seedHex);
  const authInput = join(utf8.encode('rmcsv/login/auth\0'), seed);
  try {
    const identity = await createIdentity(seed);
    const token = await sha256Hex(authInput);
    return {
      identity,
      seed: hex(seed),
      token,
      tokenHash: await sha256Hex(utf8.encode(token)),
    };
  } finally {
    seed.fill(0);
    authInput.fill(0);
  }
}

// The password manager stores the relay URL as the username and this generated
// password. Pin the first trusted revision even on a browser with no local state.
// Layout: 32-byte vault, 32-byte seed, big-endian uint64 sequence, 32-byte head ID,
// SHA-256 checksum of the canonical relay URL and preceding fields.
const loginPrefix = 'rmcsv1.';
const loginBodySize = 104;
const loginKeySize = loginBodySize + 32;

async function loginChecksum(url: string, body: Uint8Array) {
  const input = join(utf8.encode('rmcsv/login/key-v1\0' + relayURL(url) + '\0'), body);
  try {
    return await sha256(input);
  } finally {
    input.fill(0);
  }
}

function base64url(bytes: Uint8Array): string {
  return btoa(String.fromCharCode(...bytes))
    .replaceAll('+', '-')
    .replaceAll('/', '_')
    .replace(/=+$/, '');
}

interface LoginKey {
  vault: string;
  seed: string;
  sequence: number;
  headID: string;
}

export async function encodeLoginKey({
  url,
  vault,
  seed,
  sequence,
  headID,
}: LoginKey & { url: string }): Promise<string> {
  check(positiveInteger(sequence), 'Invalid initial revision');
  const rawSeed = fromID(seed);
  const body = join(fromID(vault), rawSeed, uint64(sequence), fromID(headID));
  rawSeed.fill(0);
  try {
    const bytes = join(body, await loginChecksum(url, body));
    try {
      return loginPrefix + base64url(bytes);
    } finally {
      bytes.fill(0);
    }
  } finally {
    body.fill(0);
  }
}

export async function decodeLoginKey(password: string, url: string): Promise<LoginKey> {
  const error = 'Check the saved storage address and sign-in key.';
  check(
    typeof password === 'string' &&
      password.length === loginPrefix.length + Math.ceil((loginKeySize * 4) / 3) &&
      password.startsWith(loginPrefix),
    error,
  );
  const encoded = password.slice(loginPrefix.length);
  check(/^[A-Za-z0-9_-]+$/.test(encoded), error);
  const bytes = Uint8Array.from(atob(encoded.replaceAll('-', '+').replaceAll('_', '/')), (c) =>
    c.charCodeAt(0),
  );
  try {
    check(bytes.length === loginKeySize && base64url(bytes) === encoded, error);
    const checksum = await loginChecksum(url, bytes.subarray(0, loginBodySize));
    check(
      checksum.every((b, i) => b === bytes[loginBodySize + i]),
      error,
    );
    const sequence = Number(new DataView(bytes.buffer).getBigUint64(64, false));
    check(positiveInteger(sequence), error);
    return {
      vault: hex(bytes.subarray(0, 32)),
      seed: hex(bytes.subarray(32, 64)),
      sequence,
      headID: hex(bytes.subarray(72, loginBodySize)),
    };
  } finally {
    bytes.fill(0);
  }
}
