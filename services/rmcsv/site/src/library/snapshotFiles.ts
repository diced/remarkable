import type { Access, SignedHead } from '../protocol/types';
import { isRecord } from '../protocol/types';
import { openObject, sha256Hex } from '../protocol/crypto';
import { parseJSON } from '../protocol/transport';
import { get, objectBatchReader, objectBatchSize } from './relayReads';

export const chunkSize = 1 << 20;
export const maxExport = 256 * chunkSize;
const idRE = /^[0-9a-f]{64}$/;
const encoder = new TextEncoder();

export type FileEntry = { path: string; dir: false; size: number; hash: string; chunks: string[] };
export type Entry = FileEntry | { path: string; dir: true };
function byteOrder(a: Uint8Array, b: Uint8Array) {
  for (let i = 0; i < Math.min(a.length, b.length); ++i) if (a[i] !== b[i]) return a[i] - b[i];
  return a.length - b.length;
}

function entriesFor(m: unknown, access: Access) {
  if (
    !isRecord(m) ||
    m.version !== 2 ||
    m.epoch !== access.epoch ||
    !Array.isArray(m.entries) ||
    m.entries.length > 200000
  ) {
    throw Error('Unsupported library manifest or key period.');
  }
  const entries = new Map<string, Entry>();
  const rows: unknown[] = m.entries;
  let previous = new Uint8Array();
  for (const e of rows) {
    if (!isRecord(e) || typeof e.path !== 'string' || e.path.includes('\\') || e.path.includes('\0'))
      throw Error('Invalid library path.');
    const path = encoder.encode(e.path),
      parts = e.path.split('/');
    if (
      path.length > 4096 ||
      byteOrder(previous, path) >= 0 ||
      parts.some((s) => !s || s === '.' || s === '..')
    )
      throw Error('Invalid library path.');
    if (parts.length > 1 && !entries.get(e.path.slice(0, e.path.lastIndexOf('/')))?.dir)
      throw Error('Missing library folder.');
    previous = path;
    const size = e.size ?? 0;
    const chunks = e.chunks ?? [];
    if (
      typeof size !== 'number' ||
      !Number.isSafeInteger(size) ||
      size < 0 ||
      size > 2 ** 40 ||
      !Array.isArray(chunks) ||
      (e.dir !== undefined && typeof e.dir !== 'boolean')
    )
      throw Error('Invalid library entry.');
    if (e.dir) {
      if (size || e.hash || chunks.length) throw Error('Invalid folder entry.');
      entries.set(e.path, { path: e.path, dir: true });
      continue;
    }
    if (
      typeof e.hash !== 'string' ||
      !idRE.test(e.hash) ||
      chunks.length !== Math.ceil(size / chunkSize) ||
      !chunks.every((v: unknown): v is string => typeof v === 'string' && idRE.test(v))
    ) {
      throw Error('Invalid document entry.');
    }
    entries.set(e.path, { path: e.path, dir: false, size, hash: e.hash, chunks });
  }
  return entries;
}

export class LibraryKeyError extends Error {}

async function object(
  access: Access,
  id: string,
  kind: 'chunk' | 'manifest',
  epoch: number,
  signal?: AbortSignal,
  cached?: Uint8Array<ArrayBuffer>,
): Promise<Uint8Array<ArrayBuffer>> {
  if (!idRE.test(id)) throw Error('Invalid encrypted object address.');
  const limit = kind === 'chunk' ? chunkSize + 8192 : 16 * chunkSize + 8192;
  const b = cached ?? (await get(access, '/objects/' + id, limit, signal));
  if ((await sha256Hex(b)) !== id) throw Error('Encrypted object failed verification.');
  try {
    return await openObject(access, kind, b, epoch);
  } catch (error) {
    // The signed head and ciphertext digest have already been checked. A new
    // encryption period can make this manifest unreadable to a remembered key.
    if (kind === 'manifest' && isRecord(error) && error.name === 'OperationError') {
      throw new LibraryKeyError('The saved key could not open the latest backup.');
    }
    throw error;
  }
}

export async function fileBytes(
  access: Access,
  epoch: number,
  e: FileEntry,
  signal?: AbortSignal,
  chunks?: ReadonlyMap<string, Uint8Array<ArrayBuffer>>,
) {
  signal?.throwIfAborted();
  if (e.size > maxExport) throw Error('Browser downloads support up to 256 MiB per document.');
  const readChunk = async (index: number) => {
    const content = await object(
      access,
      e.chunks[index],
      'chunk',
      epoch,
      signal,
      chunks?.get(e.chunks[index]),
    );
    if (content.length !== Math.min(chunkSize, e.size - index * chunkSize)) {
      content.fill(0);
      throw Error('Invalid document chunk length.');
    }
    return content;
  };

  // Small metadata files and most previews already fit in one decrypted buffer.
  const result = e.chunks.length === 1 ? await readChunk(0) : new Uint8Array(e.size);
  if (e.chunks.length > 1) {
    for (let first = 0; first < e.chunks.length; first += 4) {
      const reads = e.chunks.slice(first, first + 4).map(async (_, offset) => {
        const index = first + offset;
        const content = await readChunk(index);
        result.set(content, index * chunkSize);
        content.fill(0);
      });
      const failed = (await Promise.allSettled(reads)).find((r) => r.status === 'rejected');
      if (failed) {
        result.fill(0);
        throw failed.reason;
      }
    }
  }
  const digest = await sha256Hex(result);
  if (signal?.aborted) {
    result.fill(0);
    signal.throwIfAborted();
  }
  if (digest !== e.hash) {
    result.fill(0);
    throw Error('Document checksum failed.');
  }
  return result;
}

export async function readManifest(access: Access, head: SignedHead, signal?: AbortSignal) {
  const plaintext = await object(access, head.manifest, 'manifest', access.epoch, signal);
  try {
    return entriesFor(parseJSON(plaintext), access);
  } finally {
    plaintext.fill(0);
  }
}

// ZIP consumes the manifest in order. Keep one window of small ciphertexts and
// decrypt each member just before it is written. Large files use their normal chunk reader.
export function archiveFileReader(
  access: Access,
  epoch: number,
  members: readonly Entry[],
  signal?: AbortSignal,
) {
  const readBatch = objectBatchReader(access, signal);
  let end = 0;
  let chunks: ReadonlyMap<string, Uint8Array<ArrayBuffer>> | undefined;
  return async (file: FileEntry, index: number) => {
    signal?.throwIfAborted();
    if (index >= end) {
      end = index + objectBatchSize;
      const files = members.slice(index, end).filter((e) => !e.dir);
      chunks = await readBatch(files);
    }
    return fileBytes(access, epoch, file, signal, chunks);
  };
}
