import { ciphertextSize, verifyHead } from '../protocol/crypto';
import { fetchRelay, parseJSON, readBytes, relayURL } from '../protocol/transport';
import { readSignedHead, type Access } from '../protocol/types';

export const objectBatchSize = 16;

// Refill a free slot immediately. On failure, stop siblings and let them
// finish before the caller clears any shared destination buffers.
export async function readInParallel(
  count: number,
  limit: number,
  signal: AbortSignal | undefined,
  read: (index: number, life: AbortSignal) => Promise<void>,
) {
  if (!count) return;
  const stop = new AbortController();
  const life = signal ? AbortSignal.any([signal, stop.signal]) : stop.signal;
  let next = 0;
  async function run() {
    try {
      while (next < count && !life.aborted) await read(next++, life);
    } catch (error) {
      stop.abort(error);
    }
  }
  await Promise.all(Array.from({ length: Math.min(count, limit) }, run));
  life.throwIfAborted();
}

function request(access: Access, path: string, signal?: AbortSignal) {
  return fetchRelay(relayURL(access.url) + '/v2/vaults/' + access.vault + path, access.readToken, {}, signal);
}

export async function get(access: Access, path: string, limit: number, signal?: AbortSignal) {
  const r = await request(access, path, signal);
  if (!r.ok)
    throw Error('The storage server could not supply the library. Your last trusted revision is preserved.');
  return readBytes(r, limit);
}

// An older relay may reject a batch route, or a network interruption may look
// identical to a CORS rejection. Fall back for this operation and probe on the next one.
function batchReader(access: Access, route: string) {
  let available = true;
  return async (args: string, limit: number, signal?: AbortSignal) => {
    if (!available) return null;
    let response: Response | undefined;
    try {
      response = await request(access, '/' + route + '/' + args, signal);
    } catch (error) {
      signal?.throwIfAborted();
      if (!(error instanceof TypeError)) throw error;
    }
    if (!response || [403, 404, 405].includes(response.status)) {
      available = false;
      return null;
    }
    if (!response.ok) throw Error('The storage server could not supply the library.');
    return readBytes(response, limit);
  };
}

type BatchFile = { size: number; chunks: string[] };
export function batchEligible(file: BatchFile) {
  return file.chunks.length === 1 && ciphertextSize(file.size) <= 65536;
}

// Select small, one-chunk files. Their ordinary object and file verification
// paths authenticate every slice before using its plaintext.
export function objectBatchReader(access: Access) {
  const read = batchReader(access, 'object-batch');
  return async (files: readonly BatchFile[], signal?: AbortSignal) => {
    const sizes = new Map<string, number>();
    let repeated = false;
    for (const file of files) {
      if (!batchEligible(file)) continue;
      const id = file.chunks[0];
      repeated ||= sizes.has(id);
      sizes.set(id, ciphertextSize(file.size));
    }
    const ids = Array.from(sizes.keys());
    if (!ids.length || (ids.length === 1 && !repeated)) return;
    const total = Array.from(sizes.values()).reduce((a, b) => a + b, 0);
    // Several native pages can reference one attachment. Fetch it once even on older relays.
    const bytes =
      ids.length === 1
        ? await get(access, '/objects/' + ids[0], total, signal)
        : await read(ids.join(','), total, signal);
    if (!bytes) return;
    if (bytes.length !== total) throw Error('Incorrect ciphertext batch length.');
    let offset = 0;
    const chunks = new Map<string, Uint8Array<ArrayBuffer>>();
    for (const [id, size] of sizes) {
      chunks.set(id, bytes.subarray(offset, offset + size));
      offset += size;
    }
    return chunks;
  };
}

// The signed tip fixes the range even if a new publication arrives mid-read.
export async function* earlierRevisions(access: Access, last: number, first: number, signal?: AbortSignal) {
  const read = batchReader(access, 'revisions');
  while (last >= first) {
    const lo = Math.max(first, last - 63);
    const count = last - lo + 1;
    const packed = count > 1 && (await read(lo + '-' + last, count * 8192, signal));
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
