import { createIdentity, restoreIdentity } from '../protocol/crypto';
import type { Grant, Identity, Invite, SignedHead, WrappedReaderKey } from '../protocol/types';
import { isRecord, readGrant, readSignedHead } from '../protocol/types';

export type PairMode = 'local' | 'portable' | 'passkey';
export type PendingInvite = Invite & { mode?: PairMode; seed?: string; loginHash?: string };
export interface SavedState {
  grant?: Grant;
  vault?: string;
  pin?: SignedHead;
  floor?: SignedHead | null;
  pending?: PendingInvite;
  setupKey?: string;
}
export interface BrowserStore {
  identity: Identity;
  state: SavedState;
  requireCurrent(): Promise<void>;
  save(value: SavedState, identity?: Identity): Promise<void>;
  close(): void;
  forget(): Promise<void>;
}

type IdentityRecord = {
  identity: Identity | { pub: string; wrappedKey: WrappedReaderKey };
  wrappingKey: CryptoKey;
  version: string;
  sessionID?: string;
} & ({ iv?: undefined; ciphertext?: undefined } | { iv: Uint8Array<ArrayBuffer>; ciphertext: ArrayBuffer });

function readState(value: unknown): SavedState {
  if (!isRecord(value)) throw Error('Invalid saved browser state.');
  const state: SavedState = {};
  if (value.grant !== undefined) state.grant = readGrant(value.grant);
  if (value.pin !== undefined) state.pin = readSignedHead(value.pin);
  if (value.floor !== undefined) state.floor = value.floor === null ? null : readSignedHead(value.floor);
  if (value.vault !== undefined) {
    if (typeof value.vault !== 'string') throw Error('Invalid saved library identity.');
    state.vault = value.vault;
  }
  if (value.setupKey !== undefined) {
    if (typeof value.setupKey !== 'string') throw Error('Invalid saved setup key.');
    state.setupKey = value.setupKey;
  }
  if (value.pending !== undefined) {
    if (!isRecord(value.pending)) throw Error('Invalid saved pairing link.');
    const { url, vault, secret, expires, mode, seed, loginHash } = value.pending;
    if (
      typeof url !== 'string' ||
      typeof vault !== 'string' ||
      typeof secret !== 'string' ||
      typeof expires !== 'number' ||
      (mode !== undefined && mode !== 'local' && mode !== 'portable' && mode !== 'passkey') ||
      (seed !== undefined && typeof seed !== 'string') ||
      (loginHash !== undefined && typeof loginHash !== 'string')
    )
      throw Error('Invalid saved pairing link.');
    state.pending = { url, vault, secret, expires, mode, seed, loginHash };
  }
  return state;
}

const decoder = new TextDecoder('utf-8', { fatal: true });
const label = new TextEncoder().encode('rmcsv/browser-state/v1');

function dbOpen(): Promise<IDBDatabase> {
  return new Promise((resolve, reject) => {
    const req = indexedDB.open('rmcsv-reader-v1', 1);
    req.onupgradeneeded = () => req.result.createObjectStore('browser');
    req.onsuccess = () => resolve(req.result);
    req.onerror = () => reject(req.error);
  });
}

function getRecord(db: IDBDatabase): Promise<IdentityRecord | undefined> {
  return new Promise((resolve, reject) => {
    const req: IDBRequest<IdentityRecord | undefined> = db
      .transaction('browser')
      .objectStore('browser')
      .get('identity');
    req.onsuccess = () => resolve(req.result);
    req.onerror = () => reject(req.error);
  });
}

// Read and compare in one IDB transaction so a slower tab cannot roll the pin back.
function replace(
  db: IDBDatabase,
  previous: IdentityRecord | undefined,
  record: IdentityRecord | undefined,
): Promise<void> {
  return new Promise((resolve, reject) => {
    const tx = db.transaction('browser', 'readwrite');
    const store = tx.objectStore('browser');
    const get: IDBRequest<IdentityRecord | undefined> = store.get('identity');
    let changed = false;
    get.onsuccess = () => {
      const current = get.result;
      // A newer checkpoint in this same browser session can still be signed
      // out. A stale tab must never overwrite it or erase a later login.
      if (!record && !current) return;
      const matches = record
        ? current?.version === previous?.version
        : (current?.sessionID ?? current?.version) === (previous?.sessionID ?? previous?.version);
      if (!matches) {
        changed = true;
        tx.abort();
        return;
      }
      if (record) store.put(record, 'identity');
      else store.delete('identity');
    };
    tx.oncomplete = () => resolve();
    tx.onabort = () =>
      reject(changed ? Error('This browser was updated in another tab. Reload this page.') : tx.error);
  });
}

async function loadIdentity(db: IDBDatabase): Promise<IdentityRecord> {
  const existing = await getRecord(db);
  if (existing) return existing;
  const { pub, local } = await createIdentity();
  const first = {
    identity: { pub, wrappedKey: local.wrappedKey },
    wrappingKey: local.wrappingKey,
    version: crypto.randomUUID(),
  };
  try {
    await replace(db, undefined, first);
    return first;
  } catch (error) {
    const concurrent = await getRecord(db);
    if (!concurrent) throw error;
    return concurrent;
  }
}

export async function browserState(): Promise<BrowserStore> {
  if (!window.isSecureContext || !window.crypto?.subtle)
    throw Error('Open the reader over HTTPS to pair this browser.');
  const db = await dbOpen();
  try {
    let record = await loadIdentity(db);
    const state = record.ciphertext
      ? readState(
          JSON.parse(
            decoder.decode(
              await crypto.subtle.decrypt(
                { name: 'AES-GCM', iv: record.iv, additionalData: label },
                record.wrappingKey,
                record.ciphertext,
              ),
            ),
          ),
        )
      : {};
    const store: BrowserStore = {
      identity:
        'wrappedKey' in record.identity
          ? await restoreIdentity(record.identity.pub, record.identity.wrappedKey, record.wrappingKey)
          : record.identity,
      state,
      async requireCurrent() {
        if ((await getRecord(db))?.version !== record.version)
          throw Error('Library state changed in another tab. Reload this page.');
      },
      async save(value, identity = store.identity) {
        const previous = record;
        const wrappingKey = identity.local?.wrappingKey ?? previous.wrappingKey;
        const savedIdentity = identity.local
          ? { pub: identity.pub, wrappedKey: identity.local.wrappedKey }
          : identity === store.identity
            ? previous.identity
            : identity;
        const iv = crypto.getRandomValues(new Uint8Array(12));
        const plaintext = new TextEncoder().encode(JSON.stringify(value));
        let ciphertext;
        try {
          ciphertext = await crypto.subtle.encrypt(
            { name: 'AES-GCM', iv, additionalData: label },
            wrappingKey,
            plaintext,
          );
        } finally {
          plaintext.fill(0);
        }
        // The first version also identifies existing records created before sessionID.
        const next = {
          ...previous,
          identity: savedIdentity,
          wrappingKey,
          sessionID: previous.sessionID ?? previous.version,
          version: crypto.randomUUID(),
          iv,
          ciphertext,
        };
        await replace(db, previous, next);
        record = next;
        store.state = value;
        store.identity = identity;
      },
      close() {
        db.close();
      },
      async forget() {
        await replace(db, record, undefined);
        db.close();
      },
    };
    return store;
  } catch (error) {
    db.close();
    throw error;
  }
}
