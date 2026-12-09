// A discoverable passkey unlocks this reader locally. Only its derived mailbox
// credential is presented to storage. No WebAuthn PRF result leaves this origin.
import type { Identity } from '../protocol/types';
import { isRecord } from '../protocol/types';
import { portableIdentity } from '../protocol/crypto';
import { hex, relayURL } from '../protocol/transport';

const utf8 = new TextEncoder();
const prfInput = utf8.encode('rmcsv/v2/passkey/reader-prf');
const keyInfo = utf8.encode('rmcsv/v2/passkey/reader-seed');
const unsupported =
  'This browser or passkey provider cannot unlock an encrypted reader. Use the saved sign-in key instead.';

export type PasskeyLogin = { identity: Identity; token: string; tokenHash: string; vault: string };

function requireValue(ok: unknown, message: string): asserts ok {
  if (!ok) throw new Error(message);
}

function settings(relay: string) {
  requireValue(
    window.isSecureContext &&
      window.top === window &&
      globalThis.PublicKeyCredential &&
      navigator.credentials &&
      crypto.subtle,
    unsupported,
  );
  const url = relayURL(relay);
  const rpId = location.hostname.toLowerCase().replace(/\.$/, '');
  const storage = new URL(url);
  const host = storage.hostname.toLowerCase().replace(/\.$/, '');
  // A combined service uses the reader’s origin. In a split deployment, a
  // storage host under the reader RP could also request the reader’s passkey.
  requireValue(
    storage.origin === location.origin || (host !== rpId && !host.endsWith('.' + rpId)),
    'For a separately hosted reader, use a storage hostname outside the reader’s domain or sign in with your password.',
  );
  return { url, rpId };
}

async function urlBinding(url: string) {
  return new Uint8Array(await crypto.subtle.digest('SHA-256', utf8.encode(url)));
}

function equals(a: Uint8Array, b: Uint8Array) {
  return a.length === b.length && a.every((v, i) => v === b[i]);
}

function challenge64(bytes: Uint8Array) {
  return btoa(String.fromCharCode(...bytes))
    .replaceAll('+', '-')
    .replaceAll('/', '_')
    .replace(/=+$/, '');
}

async function validateCeremony(
  credential: PublicKeyCredential,
  type: 'create' | 'get',
  challenge: Uint8Array,
  rpId: string,
) {
  const message = 'The passkey response could not be verified.';
  const response = credential.response;
  const data: unknown = JSON.parse(new TextDecoder('utf-8', { fatal: true }).decode(response.clientDataJSON));
  requireValue(
    isRecord(data) &&
      data.type === 'webauthn.' + type &&
      data.origin === location.origin &&
      !data.crossOrigin &&
      data.challenge === challenge64(challenge),
    message,
  );
  const authenticator =
    type === 'get' && 'authenticatorData' in response
      ? response.authenticatorData
      : type === 'create' &&
          'getAuthenticatorData' in response &&
          typeof response.getAuthenticatorData === 'function'
        ? response.getAuthenticatorData()
        : undefined;
  requireValue(authenticator instanceof ArrayBuffer, message);
  const bytes = new Uint8Array(authenticator);
  const rpHash = new Uint8Array(await crypto.subtle.digest('SHA-256', utf8.encode(rpId)));
  // Authenticator data contains rpIdHash followed by user presence and
  // verification flags. Require both before using the extension output.
  requireValue(bytes.length >= 37 && equals(bytes.subarray(0, 32), rpHash) && (bytes[32] & 5) === 5, message);
}

function passkeyError(error: unknown) {
  if (!(error instanceof Error) && !(isRecord(error) && typeof error.name === 'string')) return error;
  if (error.name === 'NotAllowedError' || error.name === 'AbortError') {
    return new Error('Passkey sign-in was canceled or unavailable. Try again or use the saved sign-in key.');
  }
  if (error.name === 'NotSupportedError' || error.name === 'SecurityError') return new Error(unsupported);
  return error;
}

async function assertCredential(rpId: string, allowId: ArrayBuffer | undefined, signal: AbortSignal) {
  const challenge = crypto.getRandomValues(new Uint8Array(32));
  const publicKey: PublicKeyCredentialRequestOptions = {
    rpId,
    challenge,
    userVerification: 'required',
    timeout: 120000,
    extensions: { prf: { eval: { first: prfInput } } },
  };
  if (allowId) publicKey.allowCredentials = [{ type: 'public-key', id: allowId }];
  const credential = await navigator.credentials.get({ publicKey, signal });
  requireValue(
    credential instanceof PublicKeyCredential && credential.type === 'public-key',
    'The passkey response could not be verified.',
  );
  await validateCeremony(credential, 'get', challenge, rpId);
  if (allowId)
    requireValue(
      equals(new Uint8Array(allowId), new Uint8Array(credential.rawId)),
      'The selected passkey did not match the new credential.',
    );
  return credential;
}

async function unlock(
  handle: Uint8Array<ArrayBuffer>,
  credential: PublicKeyCredential,
  binding: Uint8Array,
): Promise<PasskeyLogin> {
  requireValue(
    handle.length === 64 && equals(handle.subarray(32), binding),
    'This passkey belongs to a different storage account.',
  );
  const first = credential.getClientExtensionResults().prf?.results?.first;
  requireValue(first, unsupported);
  const output = ArrayBuffer.isView(first)
    ? new Uint8Array(first.buffer, first.byteOffset, first.byteLength)
    : new Uint8Array(first);
  requireValue(output.length === 32, unsupported);
  let seed: Uint8Array<ArrayBuffer> | undefined;
  try {
    const prf = await crypto.subtle.importKey('raw', output, 'HKDF', false, ['deriveBits']);
    seed = new Uint8Array(
      await crypto.subtle.deriveBits(
        {
          name: 'HKDF',
          hash: 'SHA-256',
          salt: handle,
          info: keyInfo,
        },
        prf,
        256,
      ),
    );
    const { identity, token, tokenHash } = await portableIdentity(hex(seed));
    return { identity, token, tokenHash, vault: hex(handle.subarray(0, 32)) };
  } finally {
    output.fill(0);
    seed?.fill(0);
  }
}

export async function createPasskey(
  vault: string,
  relay: string,
  signal: AbortSignal,
): Promise<PasskeyLogin> {
  const { url, rpId } = settings(relay);
  requireValue(typeof vault === 'string' && /^[0-9a-f]{64}$/.test(vault), 'Invalid tablet identity.');
  try {
    const caps = await PublicKeyCredential.getClientCapabilities?.();
    if (caps?.['extension:prf'] === false) throw new Error(unsupported);
    const binding = await urlBinding(url);
    const handle = new Uint8Array(64);
    handle.set(Uint8Array.from(vault.match(/../g) ?? [], (b) => parseInt(b, 16)));
    handle.set(binding, 32);
    const challenge = crypto.getRandomValues(new Uint8Array(32));
    const created = await navigator.credentials.create({
      signal,
      publicKey: {
        rp: { id: rpId, name: 'rmcsv' },
        user: { id: handle, name: 'My notebooks', displayName: 'My notebooks' },
        challenge,
        pubKeyCredParams: [
          { type: 'public-key', alg: -7 },
          { type: 'public-key', alg: -257 },
        ],
        authenticatorSelection: {
          residentKey: 'required',
          requireResidentKey: true,
          userVerification: 'required',
        },
        attestation: 'none',
        timeout: 120000,
        extensions: { prf: { eval: { first: prfInput } } },
      },
    });
    requireValue(
      created instanceof PublicKeyCredential && created.type === 'public-key',
      'The passkey response could not be verified.',
    );
    await validateCeremony(created, 'create', challenge, rpId);
    const prf = created.getClientExtensionResults().prf;
    requireValue(prf?.enabled === true, unsupported);
    // Many authenticators support evaluation only during assertions.
    const credential = prf.results?.first ? created : await assertCredential(rpId, created.rawId, signal);
    return await unlock(handle, credential, binding);
  } catch (error) {
    throw passkeyError(error);
  }
}

export async function usePasskey(relay: string, signal: AbortSignal): Promise<PasskeyLogin> {
  const { url, rpId } = settings(relay);
  try {
    const credential = await assertCredential(rpId, undefined, signal);
    const { response } = credential;
    requireValue(
      'userHandle' in response && response.userHandle instanceof ArrayBuffer,
      'This passkey belongs to a different storage account.',
    );
    const handle = new Uint8Array(response.userHandle);
    return await unlock(handle, credential, await urlBinding(url));
  } catch (error) {
    throw passkeyError(error);
  }
}
