import { createIdentity, restoreIdentity } from '../protocol/crypto';
import type { SaveCheckpoint } from '../library/types';
import type { Grant, Identity, Invite, SignedHead, WrappedReaderKey } from '../protocol/types';
import { isRecord, readGrant, readSignedHead } from '../protocol/types';

export type PairMode = 'local' | 'passkey';
export type PendingInvite = Invite & { mode?: PairMode; loginHash?: string };
export interface SavedState {
  grant?: Grant;
  vault?: string;
  pin?: SignedHead;
  floor?: SignedHead | null;
  pending?: PendingInvite;
}
export interface BrowserStore {
  identity: Identity;
  state: SavedState;
  requireCurrent(): Promise<void>;
  save(value: SavedState, identity?: Identity): Promise<void>;
  saveCheckpoint: SaveCheckpoint;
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
  if (value.pending !== undefined) {
    if (!isRecord(value.pending)) throw Error('Invalid saved pairing link.');
    const { url, vault, secret, expires, mode, loginHash } = value.pending;
    // An interrupted pairing from a retired method must not block an existing
    // library, resume as another method, or carry its data into a later save.
    if (mode !== undefined && mode !== 'local' && mode !== 'passkey') return state;
    if (
      typeof url !== 'string' ||
      typeof vault !== 'string' ||
      typeof secret !== 'string' ||
      typeof expires !== 'number' ||
      (loginHash !== undefined && typeof loginHash !== 'string')
    )
      throw Error('Invalid saved pairing link.');
    state.pending = { url, vault, secret, expires, mode, loginHash };
  }
  return state;
}

const decoder = new TextDecoder('utf-8', { fatal: true });
const label = new TextEncoder().encode('rmcsv/browser-state/v1');

export class BrowserChangedError extends Error {
  constructor(readonly canRefresh = false) {
    super('Library state changed in another tab. Reload this page.');
  }
}

function sameSession(a: IdentityRecord, b: IdentityRecord) {
  return (a.sessionID ?? a.version) === (b.sessionID ?? b.version) && a.identity.pub === b.identity.pub;
}

async function openState(
  record: IdentityRecord,
  key = record.wrappingKey,
): Promise<{ state: SavedState; migrate: boolean }> {
  if (!record.ciphertext) return { state: {}, migrate: false };
  const data = await crypto.subtle.decrypt(
    { name: 'AES-GCM', iv: record.iv, additionalData: label },
    key,
    record.ciphertext,
  );
  try {
    const raw: unknown = JSON.parse(decoder.decode(data));
    const state = readState(raw);
    // Older clients could store setup material even with an approved grant.
    // Drop it on first use, including when the signed revision never changes.
    const migrate =
      isRecord(raw) &&
      (Object.keys(raw).some((name) => !Object.hasOwn(state, name)) ||
        (isRecord(raw.pending) &&
          Object.keys(raw.pending).some((name) => !Object.hasOwn(state.pending ?? {}, name))));
    return { state, migrate };
  } finally {
    new Uint8Array(data).fill(0);
  }
}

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
    tx.onabort = () => reject(changed ? new BrowserChangedError() : tx.error);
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
    const { state, migrate } = await openState(record);
    const store: BrowserStore = {
      identity:
        'wrappedKey' in record.identity
          ? await restoreIdentity(record.identity.pub, record.identity.wrappedKey, record.wrappingKey)
          : record.identity,
      state,
      async requireCurrent() {
        const current = await getRecord(db);
        if (current?.version !== record.version)
          throw new BrowserChangedError(current && sameSession(record, current));
      },
      async saveCheckpoint(pin, verifyAncestor) {
        const next = { ...store.state, pin, floor: null };
        try {
          await store.save(next);
        } catch (error) {
          if (!(error instanceof BrowserChangedError)) throw error;
          const current = await getRecord(db);
          if (!current || !sameSession(record, current)) throw error;
          const saved = (await openState(current, record.wrappingKey).catch(() => null))?.state;
          if (!saved?.pin || JSON.stringify(saved) !== JSON.stringify(readState({ ...next, pin: saved.pin })))
            throw error;
          if (saved.pin.sequence > pin.sequence) throw new BrowserChangedError(true);
          if (saved.pin.sequence < pin.sequence) {
            await verifyAncestor(saved.pin);
            return persist(current, next, store.identity);
          }
          // Equal revisions share a single durable write. A fork never wins.
          if (JSON.stringify(saved.pin) !== JSON.stringify(readState(next).pin)) throw error;
          record = current;
          store.state = saved;
        }
      },
      save(value, identity = store.identity) {
        return persist(record, value, identity);
      },
      close() {
        db.close();
      },
      async forget() {
        await replace(db, record, undefined);
        db.close();
      },
    };
    async function persist(previous: IdentityRecord, value: SavedState, identity: Identity) {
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
    }
    if (migrate) {
      // Use the same version check as a checkpoint write. A racing sign-out,
      // new approval or newer checkpoint must win over this cleanup.
      try {
        await store.save(state);
      } catch (error) {
        if (!(error instanceof BrowserChangedError)) throw error;
        const current = await getRecord(db);
        if (!current || !sameSession(record, current)) throw error;
        // Two tabs opening together may have done exactly the same cleanup.
        // Adopt that version only if the entire approved state is unchanged.
        const saved = await openState(current, record.wrappingKey).catch(() => null);
        if (!saved || saved.migrate || JSON.stringify(saved.state) !== JSON.stringify(state)) throw error;
        record = current;
      }
    }
    return store;
  } catch (error) {
    db.close();
    throw error;
  }
}
