import type { Grant, Invite } from './types';
import { readGrant } from './types';

const ID = /^[0-9a-f]{64}$/;
const utf8 = new TextEncoder();
const safeJSON = new TextDecoder('utf-8', { fatal: true });
export function hex(bytes: ArrayBuffer | Uint8Array): string {
  const view = bytes instanceof Uint8Array ? bytes : new Uint8Array(bytes);
  return Array.from(view, (b) => b.toString(16).padStart(2, '0')).join('');
}
export function parseJSON(bytes: AllowSharedBufferSource): unknown {
  return JSON.parse(safeJSON.decode(bytes));
}

export function relayURL(input: unknown): string {
  if (typeof input !== 'string' || /[?#]/.test(input)) throw Error('Invalid storage address.');
  const u = new URL(input);
  const local = u.protocol === 'http:' && ['127.0.0.1', '[::1]'].includes(u.hostname);
  if (
    (!local && u.protocol !== 'https:') ||
    u.username ||
    u.password ||
    u.search ||
    u.hash ||
    u.origin === location.origin
  ) {
    throw Error('Use a trusted reader site hosted separately from the storage server.');
  }
  return u.href.replace(/\/+$/, '');
}

export function parseInvite(hash: string): Invite {
  const params = new URLSearchParams(hash.replace(/^#/, ''));
  const secret = params.get('invite') ?? '';
  const vault = params.get('vault') ?? '';
  if (
    Array.from(params.keys()).sort().join(',') !== 'invite,relay,vault' ||
    !ID.test(secret) ||
    !ID.test(vault)
  ) {
    throw Error('This pairing link is incomplete. Open a fresh link from your tablet.');
  }
  return { url: relayURL(params.get('relay')), vault, secret, expires: Date.now() + 5 * 60_000 };
}

// The browser caps both declared and streamed lengths, including decoded HTTP bodies.
export async function readBytes(response: Response, limit: number): Promise<Uint8Array<ArrayBuffer>> {
  if (Number(response.headers.get('Content-Length')) > limit)
    throw Error('Storage response exceeds its size limit.');
  if (!response.body) throw Error('Storage response has no body.');
  const reader = response.body.getReader();
  let length = 0;
  const parts: Uint8Array[] = [];
  try {
    while (true) {
      const { done, value } = await reader.read();
      if (done) break;
      length += value.length;
      if (length > limit) {
        await reader.cancel();
        throw Error('Storage response exceeds its size limit.');
      }
      parts.push(value);
    }
  } finally {
    reader.releaseLock();
  }
  const result = new Uint8Array(length);
  let offset = 0;
  for (const part of parts) {
    result.set(part, offset);
    offset += part.length;
  }
  return result;
}

export async function fetchRelay(
  url: string,
  token: string,
  options: Pick<RequestInit, 'method' | 'body'> = {},
  outer?: AbortSignal,
): Promise<Response> {
  const timeout = AbortSignal.timeout(45_000);
  const signal = outer ? AbortSignal.any([timeout, outer]) : timeout;
  const headers: Record<string, string> = { Authorization: 'Bearer ' + token };
  if (options.body) headers['Content-Type'] = 'application/json';
  return fetch(url, {
    method: options.method || 'GET',
    body: options.body,
    headers,
    signal,
    redirect: 'error',
    credentials: 'omit',
    referrerPolicy: 'no-referrer',
    cache: 'no-store',
  });
}

export async function getGrant(
  invite: Invite,
  publicKey: string,
  signal: AbortSignal,
  showCode: (proof: string) => void,
  loginHash?: string,
): Promise<Grant> {
  if (!ID.test(invite.secret)) throw Error('Invalid pairing secret.');
  const secret = Uint8Array.from({ length: 32 }, (_, index) =>
    parseInt(invite.secret.slice(2 * index, 2 * index + 2), 16),
  );
  async function labelHash(label: string) {
    const labelBytes = utf8.encode('rmcsv/link/' + label + '\0');
    const joined = new Uint8Array(labelBytes.length + secret.length);
    joined.set(labelBytes);
    joined.set(secret, labelBytes.length);
    return hex(await crypto.subtle.digest('SHA-256', joined));
  }
  const [room, token, mac] = await Promise.all([
    labelHash('room'),
    labelHash('auth'),
    crypto.subtle.importKey('raw', secret, { name: 'HMAC', hash: 'SHA-256' }, false, ['sign']),
  ]);
  secret.fill(0);
  const proof = hex(
    await crypto.subtle.sign(
      'HMAC',
      mac,
      utf8.encode(
        'rmcsv/link/browser\0' + invite.vault + '\0' + publicKey + (loginHash ? '\0' + loginHash : ''),
      ),
    ),
  );
  const base = relayURL(invite.url) + '/v2/vaults/' + invite.vault + '/links/' + room;
  if (Date.now() >= invite.expires) throw Error('Pairing link expired. Open a new link from your tablet.');
  const submitted = await fetchRelay(
    base + '/request',
    token,
    { method: 'PUT', body: JSON.stringify({ reader: publicKey, proof, login_hash: loginHash || undefined }) },
    signal,
  );
  if (submitted.status !== 204)
    throw Error('The pairing link could not be used. Open a fresh link from your tablet.');
  showCode(proof);
  while (Date.now() < invite.expires) {
    signal.throwIfAborted();
    const res = await fetchRelay(base + '/grant', token, {}, signal);
    if (res.status === 200) return readGrant(parseJSON(await readBytes(res, 131072)));
    if (res.status !== 404) throw Error('Pairing closed. Open a fresh link from your tablet.');
    await new Promise<void>((resolve) => setTimeout(resolve, 1500));
  }
  throw Error('Pairing link expired. Open a new link from your tablet.');
}
