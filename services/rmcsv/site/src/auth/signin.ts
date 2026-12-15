import type { Access, Grant, Identity } from '../protocol/types';
import { readGrant } from '../protocol/types';
import type { PasskeyLogin } from './passkey';
import { openGrant } from '../protocol/crypto';
import { renewAccess } from '../library/library';
import { fetchRelay, parseJSON, readBytes, relayURL } from '../protocol/transport';

export type VerifiedLogin = { identity: Identity; grant: Grant; access: Access };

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
