import { ciphertextSize, verifyHead } from '../protocol/crypto';
import { fetchRelay, parseJSON, readBytes, relayURL } from '../protocol/transport';
import { readSignedHead, type Access } from '../protocol/types';

export const metadataBatchSize = 16;
const unsupported = new WeakMap<Access, Set<string>>();

function request(access: Access, path: string, signal?: AbortSignal) {
  return fetchRelay(relayURL(access.url) + '/v2/vaults/' + access.vault + path, access.readToken, {}, signal);
}

export async function get(access: Access, path: string, limit: number, signal?: AbortSignal) {
  const r = await request(access, path, signal);
  if (!r.ok)
    throw Error('The storage server could not supply the library. Your last trusted revision is preserved.');
  return readBytes(r, limit);
}

async function batch(access: Access, route: string, args: string, limit: number, signal?: AbortSignal) {
  if (unsupported.get(access)?.has(route)) return null;
  let r: Response | undefined;
  try {
    r = await request(access, '/' + route + '/' + args, signal);
  } catch (error) {
    signal?.throwIfAborted();
    // A separately hosted reader sees an old relay's CORS rejection as a network error.
    if (!(error instanceof TypeError)) throw error;
  }
  if (!r || [403, 404, 405].includes(r.status)) {
    const routes = unsupported.get(access) || new Set<string>();
    routes.add(route);
    unsupported.set(access, routes);
    return null;
  }
  if (!r.ok) throw Error('The storage server could not supply the library.');
  return readBytes(r, limit);
}

// Select only small, one-chunk files. The caller authenticates each returned
// slice through the ordinary object and file verification path.
export async function metadataBatch(
  access: Access,
  files: { size: number; chunks: string[] }[],
  signal?: AbortSignal,
) {
  const sizes = new Map<string, number>();
  for (const file of files) {
    const size = ciphertextSize(file.size);
    if (file.chunks.length === 1 && size <= 65536) sizes.set(file.chunks[0], size);
  }
  if (sizes.size < 2) return;
  const total = Array.from(sizes.values()).reduce((a, b) => a + b, 0);
  const bytes = await batch(access, 'object-batch', Array.from(sizes.keys()).join(','), total, signal);
  if (!bytes) return;
  if (bytes.length !== total) throw Error('Incorrect ciphertext batch length.');
  let offset = 0;
  const chunks = new Map<string, Uint8Array<ArrayBuffer>>();
  for (const [id, size] of sizes) {
    chunks.set(id, bytes.subarray(offset, offset + size));
    offset += size;
  }
  return chunks;
}

// The signed tip fixes the range even if a new publication arrives mid-read.
export async function* earlierRevisions(access: Access, last: number, first: number, signal?: AbortSignal) {
  while (last >= first) {
    const lo = Math.max(first, last - 63);
    const count = last - lo + 1;
    const packed = count > 1 && (await batch(access, 'revisions', lo + '-' + last, count * 8192, signal));
    let rows: unknown[];
    if (packed) {
      const records = parseJSON(packed);
      if (!Array.isArray(records) || records.length !== count) throw Error('Incomplete revision history.');
      rows = records;
    } else {
      // Keep fallback concurrency bounded on deployments with only single GETs.
      const low = Math.max(lo, last - 3);
      rows = await Promise.all(
        Array.from({ length: last - low + 1 }, async (_, i) =>
          parseJSON(await get(access, '/revisions/' + (low + i), 8192, signal)),
        ),
      );
    }
    for (let i = rows.length - 1; i >= 0; i--) {
      signal?.throwIfAborted();
      const head = readSignedHead(rows[i]);
      if (head.sequence !== last) throw Error('Invalid revision number.');
      yield { head, id: await verifyHead(head, access.vault) };
      last--;
    }
  }
}
