import { chatCapability } from './chatCapability';
import { isRecord, type Access } from './types';

const encoder = new TextEncoder();
const idPattern = /^[a-f0-9]{64}$/;

export function exactKeys(value: Record<string, unknown>, ...keys: string[]) {
  return Object.keys(value).length === keys.length && keys.every((key) => Object.hasOwn(value, key));
}

// Match wire.MCPActionMAC. The caller checks action-specific field names and
// NUL-free values before an edit becomes visible in the pending library.
export async function verifyMcpEdit(
  access: Access,
  id: string,
  header: Record<string, unknown>,
): Promise<number> {
  const auth = header.authorization;
  if (
    !isRecord(auth) ||
    !exactKeys(auth, 'connection', 'expires', 'mac') ||
    typeof auth.connection !== 'string' ||
    !idPattern.test(auth.connection) ||
    typeof auth.expires !== 'number' ||
    !Number.isSafeInteger(auth.expires) ||
    (auth.expires !== 0 && auth.expires <= Date.now() / 1000) ||
    typeof auth.mac !== 'string' ||
    !idPattern.test(auth.mac)
  ) {
    throw Error('Missing or expired ChatGPT edit authorization.');
  }
  const { connection, expires, mac } = auth;
  const key = await chatCapability(access, 'organize', connection, expires);
  try {
    const hmac = await crypto.subtle.importKey('raw', key, { name: 'HMAC', hash: 'SHA-256' }, false, [
      'verify',
    ]);
    const tag = Uint8Array.from({ length: 32 }, (_, i) => parseInt(mac.slice(2 * i, 2 * i + 2), 16));
    const fields = [
      access.vault,
      id,
      header.base,
      header.action,
      header.document,
      header.parent,
      header.name,
      header.favorite,
    ];
    if (!(await crypto.subtle.verify('HMAC', hmac, tag, encoder.encode(fields.join('\0')))))
      throw Error('Invalid ChatGPT edit authorization.');
    return expires;
  } finally {
    key.fill(0);
  }
}
