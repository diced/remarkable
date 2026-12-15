import { passwordParameters } from './password';
import type { Access } from '../protocol/types';
import { isRecord, readGrant } from '../protocol/types';
import type { VerifiedLogin } from './signin';
import { createIdentity, openGrant } from '../protocol/crypto';
import { renewAccess } from '../library/library';
import { fetchRelay, hex, parseJSON, readBytes, relayURL } from '../protocol/transport';

const utf8 = new TextEncoder();
const id = /^[0-9a-f]{64}$/;

const invalidCredentials = 'The username or password is incorrect.';
const unavailable = 'Could not reach the notebook server. Check your connection and try again.';

async function accountVault(url: string, username: string, signal: AbortSignal) {
  // The account namespace must match the tablet, including ASCII-only case folding.
  if (typeof username !== 'string') throw Error(invalidCredentials);
  const canonical = username.replace(/^ +| +$/g, '').replace(/[A-Z]/g, (c) => c.toLowerCase());
  if (!/^[a-z0-9][a-z0-9._-]{1,62}[a-z0-9]$/.test(canonical)) {
    throw Error(invalidCredentials);
  }
  const lookup = hex(await crypto.subtle.digest('SHA-256', utf8.encode('rmcsv/account/v1\0' + canonical)));
  const timeout = AbortSignal.timeout(15000);
  const response = await fetch(url + '/v2/accounts/' + lookup, {
    credentials: 'omit',
    redirect: 'error',
    referrerPolicy: 'no-referrer',
    cache: 'no-store',
    signal: signal ? AbortSignal.any([signal, timeout]) : timeout,
  }).catch(() => {
    throw Error(unavailable);
  });
  if (response.status === 401 || response.status === 404) throw Error(invalidCredentials);
  if (!response.ok) throw Error('The notebook server could not look up the account. Try again.');
  const info = parseJSON(await readBytes(response, 1024));
  if (!isRecord(info) || typeof info.vault !== 'string' || info.vault.length !== 64 || !id.test(info.vault)) {
    throw Error('The notebook server returned an invalid account record.');
  }
  return info.vault;
}

function binary(value: unknown) {
  if (typeof value !== 'string') throw Error('Invalid encrypted website login.');
  return Uint8Array.from(atob(value), (c) => c.charCodeAt(0));
}

// A short-lived worker keeps the memory-hard step off the UI thread. A browser
// that cannot launch workers can still open its existing password envelope.
async function derivePassword(password: Uint8Array, binding: Uint8Array, signal: AbortSignal) {
  signal.throwIfAborted();
  let worker: Worker | undefined;
  let abort: (() => void) | undefined;
  try {
    worker = new Worker(new URL('./password.worker.ts', import.meta.url), { type: 'module' });
    const job = worker;
    const key = await new Promise<Uint8Array<ArrayBuffer> | undefined>((resolve, reject) => {
      abort = () => reject(signal.reason);
      signal.addEventListener('abort', abort, { once: true });
      job.onmessage = ({ data }: MessageEvent<Uint8Array<ArrayBuffer> | null>) => {
        if (data?.length === passwordParameters.dkLen) resolve(data);
        else reject(Error('Could not process the password. Try signing in again.'));
      };
      job.onerror = (event) => {
        event.preventDefault();
        resolve(undefined);
      };
      job.postMessage({ password, binding });
    });
    if (key) return key;
  } catch (error) {
    if (worker) throw error;
  } finally {
    if (abort) signal.removeEventListener('abort', abort);
    worker?.terminate();
  }
  signal.throwIfAborted();
  const { scryptAsync } = await import('@noble/hashes/scrypt.js');
  return scryptAsync(password, binding, passwordParameters);
}

export async function signInWithUsername(
  relay: string,
  username: string,
  phrase: string,
  previous: Access | null,
  signal: AbortSignal,
): Promise<VerifiedLogin> {
  signal?.throwIfAborted();
  const url = relayURL(relay);
  const switchAccount = 'Sign out of the current account before switching accounts.';
  if (previous && relayURL(previous.url) !== url) throw Error(switchAccount);
  const vault = await accountVault(url, username, signal);
  if (previous && previous.vault !== vault) throw Error(switchAccount);
  const password = utf8.encode(phrase);
  if (!password.length || password.length > 512) throw Error(invalidCredentials);
  const binding = utf8.encode('rmcsv/phrase/v1\0' + vault);
  let keys: Uint8Array<ArrayBuffer> | undefined;
  let plaintext: Uint8Array<ArrayBuffer> | undefined;
  let seed: Uint8Array<ArrayBuffer> | undefined;
  try {
    keys = await derivePassword(password, binding, signal);
    const key = await crypto.subtle.importKey('raw', keys.subarray(0, 32), 'AES-GCM', false, ['decrypt']);
    signal?.throwIfAborted();
    const response = await fetchRelay(
      url + '/v2/vaults/' + vault + '/passphrase',
      hex(keys.subarray(32)),
      {},
      signal,
    ).catch(() => {
      throw Error(unavailable);
    });
    if (response.status === 401 || response.status === 404) throw Error(invalidCredentials);
    if (!response.ok) throw Error('The notebook server could not open the login.');
    const box = parseJSON(await readBytes(response, 131072));
    if (!isRecord(box)) throw Error('Invalid encrypted website login.');
    const sealed = binary(box.sealed);
    if (box.version !== 1 || sealed.length < 28) throw Error('Invalid encrypted website login.');
    plaintext = new Uint8Array(
      await crypto.subtle.decrypt(
        {
          name: 'AES-GCM',
          iv: sealed.subarray(0, 12),
          additionalData: binding,
        },
        key,
        sealed.subarray(12),
      ),
    );
    const record = parseJSON(plaintext);
    if (!isRecord(record)) throw Error('Invalid encrypted website login.');
    const grant = readGrant(record.grant);
    seed = binary(record.seed);
    if (seed.length !== 32) throw Error('Invalid website reader identity.');
    const identity = await createIdentity(seed);
    const access = await renewAccess(await openGrant(identity, grant, vault), previous, signal);
    if (relayURL(access.url) !== url) throw Error('The login belongs to another notebook server.');
    return { identity, grant, access };
  } finally {
    password.fill(0);
    keys?.fill(0);
    plaintext?.fill(0);
    seed?.fill(0);
  }
}
