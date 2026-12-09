import type { Access, Grant, Identity } from '../protocol/types';
import { readGrant, readSignedHead } from '../protocol/types';
import type { PasskeyLogin } from './passkey';
import { openGrant, decodeLoginKey, portableIdentity, verifyHead } from '../protocol/crypto';
import { renewAccess } from '../library/library';
import { fetchRelay, parseJSON, readBytes, relayURL } from '../protocol/transport';

export type VerifiedLogin = { identity: Identity; grant: Grant; access: Access };

// A saved credential commits to both the relay origin and the signed revision
// seen when the credential was created. The relay cannot substitute a vault.
export async function signIn(
  rawURL: string,
  password: string,
  previous: Access | null,
  existingPublic: string,
  signal: AbortSignal,
): Promise<VerifiedLogin> {
  const url = relayURL(rawURL);
  const { vault, seed, sequence, headID } = await decodeLoginKey(password, url);
  const { identity, token } = await portableIdentity(seed);
  if (previous && (identity.pub !== existingPublic || previous.vault !== vault || previous.url !== url)) {
    throw Error('Forget the current library before signing in to another one.');
  }
  const base = url + '/v2/vaults/' + vault;
  const r = await fetchRelay(base + '/readers/' + identity.pub, token, {}, signal);
  if (!r.ok) throw Error('The saved sign-in could not be opened. Check the address and key.');
  const grant = readGrant(parseJSON(await readBytes(r, 131072)));
  const fresh = await openGrant(identity, grant, vault);
  if (relayURL(fresh.url) !== url) throw Error('The approval names a different storage server.');
  if (fresh.checkpoint.sequence < sequence)
    throw Error('Storage returned an approval older than your saved sign-in.');
  let cursor = fresh.checkpoint,
    id = await verifyHead(cursor, vault);
  while (cursor.sequence > sequence) {
    const next = cursor.sequence - 1;
    const rev = await fetchRelay(base + '/revisions/' + next, fresh.readToken, {}, signal);
    if (!rev.ok) throw Error('The saved library revision is unavailable.');
    const parent = readSignedHead(parseJSON(await readBytes(rev, 8192)));
    id = await verifyHead(parent, vault);
    if (parent.sequence !== next || cursor.parent !== id)
      throw Error('The signed approval disagrees with the saved revision history.');
    cursor = parent;
  }
  if (id !== headID) throw Error('The signed approval disagrees with your saved sign-in.');
  const access = await renewAccess(fresh, previous, signal);
  return { identity, grant, access };
}

export async function signInPasskey(
  credential: PasskeyLogin,
  url: string,
  previous: Access | null,
  existingPublic: string,
  signal: AbortSignal,
): Promise<VerifiedLogin> {
  const { identity, token, vault } = credential;
  if (previous && (identity.pub !== existingPublic || previous.vault !== vault || previous.url !== url)) {
    throw Error('Forget the current library before signing in to another one.');
  }
  const r = await fetchRelay(url + '/v2/vaults/' + vault + '/readers/' + identity.pub, token, {}, signal);
  if (!r.ok) throw Error('This passkey has no current tablet approval on that server.');
  const grant = readGrant(parseJSON(await readBytes(r, 131072)));
  const access = await renewAccess(await openGrant(identity, grant, vault), previous, signal);
  if (relayURL(access.url) !== url) throw Error('The approval names a different storage server.');
  return { identity, grant, access };
}
