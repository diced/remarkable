export interface SignedHead {
  vault: string;
  sequence: number;
  parent: string;
  manifest: string;
  signature: string;
}

export interface Grant {
  vault: string;
  recipient: string;
  signature: string;
  ciphertext: string;
}

export interface WrappedReaderKey {
  iv: Uint8Array<ArrayBuffer>;
  ciphertext: ArrayBuffer;
}
export interface Identity {
  pub: string;
  privateKey: CryptoKey;
  local?: { wrappingKey: CryptoKey; wrappedKey: WrappedReaderKey };
}

export interface Access {
  vault: string;
  url: string;
  checkpoint: SignedHead;
  grantFloor?: SignedHead;
  epoch: number;
  key: CryptoKey;
  keyFingerprint: string;
  readToken: string;
  previousKeys?: Record<number, CryptoKey>;
}

export interface Invite {
  url: string;
  vault: string;
  secret: string;
  expires: number;
}

export function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

// Wire shape is checked before signature verification in verifyHead and openGrant.
export function readSignedHead(value: unknown): SignedHead {
  if (!isRecord(value)) throw Error('Invalid tablet revision');
  const { vault, sequence, parent, manifest, signature } = value;
  if (
    typeof vault !== 'string' ||
    typeof sequence !== 'number' ||
    typeof parent !== 'string' ||
    typeof manifest !== 'string' ||
    typeof signature !== 'string'
  )
    throw Error('Invalid tablet revision');
  return { vault, sequence, parent, manifest, signature };
}

export function readGrant(value: unknown): Grant {
  if (!isRecord(value)) throw Error('Invalid tablet approval');
  const { vault, recipient, signature, ciphertext } = value;
  if (
    typeof vault !== 'string' ||
    typeof recipient !== 'string' ||
    typeof signature !== 'string' ||
    typeof ciphertext !== 'string'
  )
    throw Error('Invalid tablet approval');
  return { vault, recipient, signature, ciphertext };
}
