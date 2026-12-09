import { earlierRevisions, get, metadataBatch, metadataBatchSize } from './relayReads';
import { verifyHead, openObject, sha256Hex } from '../protocol/crypto';
import { parseJSON } from '../protocol/transport';
import { isRecord, readSignedHead } from '../protocol/types';
import type { Access, SignedHead } from '../protocol/types';
import type { SignedLibrary, LibraryDocument } from './types';
import { withWebChanges } from './pending';
import { storedZip } from './zip';

const chunkSize = 1 << 20;
const maxExport = 256 * chunkSize;
const idRE = /^[0-9a-f]{64}$/;
const uuidRE = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;
const encoder = new TextEncoder();

type FileEntry = { path: string; dir: false; size: number; hash: string; chunks: string[] };
type Entry = FileEntry | { path: string; dir: true };
type Metadata = Pick<
  LibraryDocument,
  'title' | 'parent' | 'modified' | 'pinned' | 'trash' | 'lastOpenedPage'
> & {
  isFolder: boolean;
};
type CachedMetadata = { chunk: string | undefined; hash: string; size: number; value: Metadata };
type CachedCatalog = {
  catalog: SignedLibrary;
  metadata: ReadonlyMap<string, CachedMetadata>;
  ownTrash: ReadonlySet<string>;
};

// Reuse verified catalogs only within the access session that opened them.
const catalogs = new WeakMap<Access, CachedCatalog>();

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

async function authenticatedHead(
  access: Access,
  signal?: AbortSignal,
  knownHead?: SignedHead,
): Promise<SignedHead> {
  const head = knownHead ?? readSignedHead(parseJSON(await get(access, '/head', 8192, signal)));
  const tip = { head, id: await verifyHead(head, access.vault) };
  const pin = access.checkpoint,
    pinID = await verifyHead(pin, access.vault);
  const floor = access.grantFloor,
    floorID = floor && (await verifyHead(floor, access.vault));
  if (tip.head.sequence < pin.sequence || (floor && tip.head.sequence < floor.sequence))
    throw Error('Storage returned an older library.');
  function checkFloor(sequence: number, id: string) {
    if (floor?.sequence === sequence && id !== floorID)
      throw Error('Library disagrees with the tablet approval.');
  }
  checkFloor(pin.sequence, pinID);
  checkFloor(tip.head.sequence, tip.id);
  let cursor = tip;
  for await (const parent of earlierRevisions(access, tip.head.sequence - 1, pin.sequence + 1, signal)) {
    if (parent.id !== cursor.head.parent) throw Error('Library revision history diverged.');
    checkFloor(parent.head.sequence, parent.id);
    cursor = parent;
  }
  if ((cursor.head.sequence === pin.sequence ? cursor.id : cursor.head.parent) !== pinID)
    throw Error('Library disagrees with your last trusted revision.');
  return tip.head;
}

// Link a verified tablet grant to the history already trusted by this browser.
export async function renewAccess(
  fresh: Access,
  previous?: Access | null,
  signal?: AbortSignal,
): Promise<Access> {
  if (!previous) return fresh;
  if (
    fresh.vault !== previous.vault ||
    fresh.url !== previous.url ||
    fresh.epoch < previous.epoch ||
    fresh.checkpoint.sequence < previous.checkpoint.sequence
  )
    throw Error('Stale or conflicting approval.');
  if (fresh.epoch === previous.epoch && fresh.keyFingerprint !== previous.keyFingerprint) {
    throw Error('Conflicting key for this encryption period.');
  }
  let pin = previous.checkpoint;
  const floor = previous.grantFloor;
  if (floor && floor.sequence > pin.sequence) {
    if (
      fresh.checkpoint.sequence < floor.sequence ||
      (fresh.checkpoint.sequence === floor.sequence && fresh.checkpoint.signature !== floor.signature)
    ) {
      throw Error('Approval conflicts with the previously accepted tablet revision.');
    }
    if (fresh.checkpoint.sequence > floor.sequence) {
      // An interrupted renewal may have saved the prior grant before its branch
      // was checked. Prove that branch before using it as the next anchor.
      pin = await authenticatedHead(previous, signal, floor);
    }
  }
  if (fresh.checkpoint.sequence === pin.sequence && fresh.checkpoint.signature !== pin.signature) {
    throw Error('Conflicting tablet revision.');
  }
  const previousKeys = { ...previous.previousKeys };
  if (fresh.epoch > previous.epoch) previousKeys[previous.epoch] = previous.key;
  return {
    ...fresh,
    previousKeys,
    checkpoint: pin,
    grantFloor: fresh.checkpoint.sequence > pin.sequence ? fresh.checkpoint : undefined,
  };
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

async function fileBytes(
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

async function readMetadata(
  access: Access,
  epoch: number,
  entry: FileEntry,
  signal?: AbortSignal,
  chunks?: ReadonlyMap<string, Uint8Array<ArrayBuffer>>,
): Promise<Metadata> {
  const bytes = await fileBytes(access, epoch, entry, signal, chunks);
  let m: unknown;
  try {
    m = parseJSON(bytes);
  } finally {
    bytes.fill(0);
  }
  if (
    !isRecord(m) ||
    (m.type !== 'CollectionType' && m.type !== 'DocumentType') ||
    typeof m.visibleName !== 'string' ||
    (m.parent != null && typeof m.parent !== 'string')
  )
    throw Error('Invalid document metadata.');
  const rawTime = m.lastModified;
  const stamp =
    typeof rawTime === 'number' || (typeof rawTime === 'string' && /^\d+$/.test(rawTime))
      ? Number(rawTime)
      : Date.parse(typeof rawTime === 'string' ? rawTime : '');
  return {
    lastOpenedPage:
      m.lastOpenedPage == null
        ? undefined
        : typeof m.lastOpenedPage === 'number' || typeof m.lastOpenedPage === 'string'
          ? Number(m.lastOpenedPage)
          : 0,
    isFolder: m.type === 'CollectionType',
    title: m.visibleName,
    parent: m.parent || '',
    modified: Number.isFinite(new Date(stamp).getTime()) && stamp > 0 ? stamp : null,
    pinned: m.pinned === true,
    trash: m.deleted === true || m.parent === 'trash',
  };
}

function belongsTo(id: string, name: string) {
  return typeof name === 'string' && (name === id || name.startsWith(id + '/') || name.startsWith(id + '.'));
}

async function loadDocuments(
  access: Access,
  epoch: number,
  entries: ReadonlyMap<string, Entry>,
  previousMetadata: ReadonlyMap<string, CachedMetadata> | undefined,
  signal?: AbortSignal,
) {
  const metadata = [...entries.values()].filter(
    (e) => e.path.endsWith('.metadata') && uuidRE.test(e.path.slice(0, -9)),
  );
  const docs = new Map<string, LibraryDocument>();
  const verifiedMetadata = new Map<string, CachedMetadata>();
  function add(id: string, record: CachedMetadata) {
    verifiedMetadata.set(id, record);
    const { isFolder, title, ...fields } = record.value;
    const kind = isFolder
      ? 'folder'
      : entries.has(id + '.epub')
        ? 'epub'
        : entries.has(id + '.pdf')
          ? 'pdf'
          : 'notebook';
    docs.set(id, { id, title: title || id, kind, ...fields, folder: '' });
  }
  const missing: FileEntry[] = [];
  for (const e of metadata) {
    if (e.dir || e.size > chunkSize) throw Error('Invalid native metadata file.');
    const id = e.path.slice(0, -9);
    const record = previousMetadata?.get(id);
    if (record && record.chunk === e.chunks[0] && record.hash === e.hash && record.size === e.size)
      add(id, record);
    else missing.push(e);
  }
  for (let i = 0; i < missing.length; i += metadataBatchSize) {
    const files = missing.slice(i, i + metadataBatchSize);
    const chunks = await metadataBatch(access, files, signal);
    for (let n = 0; n < files.length; n += 4) {
      await Promise.all(
        files.slice(n, n + 4).map(async (e) => {
          add(e.path.slice(0, -9), {
            chunk: e.chunks[0],
            hash: e.hash,
            size: e.size,
            value: await readMetadata(access, epoch, e, signal, chunks),
          });
        }),
      );
    }
  }
  for (const doc of docs.values()) {
    const names: string[] = [];
    const seen = new Set<string>();
    let parent = docs.get(doc.parent);
    while (parent) {
      if (seen.size >= 128 || seen.has(parent.id) || parent.kind !== 'folder')
        throw Error('Invalid folder hierarchy.');
      seen.add(parent.id);
      names.unshift(parent.title);
      doc.trash ||= parent.trash;
      parent = docs.get(parent.parent);
    }
    doc.folder = names.join('/');
  }

  return { docs, verifiedMetadata };
}

async function signedLibrary(access: Access, signal?: AbortSignal): Promise<CachedCatalog> {
  const head = await authenticatedHead(access, signal);
  signal?.throwIfAborted();
  const previous = catalogs.get(access);
  if (previous?.catalog.head.signature === head.signature) return previous;
  const plaintext = await object(access, head.manifest, 'manifest', access.epoch, signal);
  let entries: Map<string, Entry>;
  try {
    entries = entriesFor(parseJSON(plaintext), access);
  } finally {
    plaintext.fill(0);
  }
  const epoch = access.epoch;
  const { docs, verifiedMetadata } = await loadDocuments(access, epoch, entries, previous?.metadata, signal);
  signal?.throwIfAborted();
  // The manifest may hold hundreds of thousands of files. Build the document
  // index once so navigating or exporting a single notebook only visits its files.
  const documentMembers = new Map<string, Entry[]>();
  for (const e of entries.values()) {
    const id = e.path.slice(0, 36);
    if (!docs.has(id) || !belongsTo(id, e.path)) continue;
    let members = documentMembers.get(id);
    if (!members) {
      members = [];
      documentMembers.set(id, members);
    }
    members.push(e);
  }
  const catalog: SignedLibrary = {
    async screen(after, signal) {
      const { screenFrame } = await import('../screen/frames');
      return screenFrame(access, after, signal);
    },
    head,
    docs,
    files(id) {
      return (documentMembers.get(id) ?? []).filter((e) => !e.dir).map((e) => e.path);
    },
    async readFile(id, name, maxBytes = maxExport, signal) {
      if (!docs.has(id) || !belongsTo(id, name)) throw Error('This file is outside the selected document.');
      const file = entries.get(name);
      if (!file || file.dir || !Number.isSafeInteger(maxBytes) || maxBytes < 0 || file.size > maxBytes)
        throw Error('Document file is unavailable or too large.');
      return fileBytes(access, epoch, file, signal);
    },
    async download(id, format, signal) {
      signal?.throwIfAborted();
      const doc = docs.get(id);
      if (!doc || doc.kind === 'folder') throw Error('Select a document.');
      if (format === true || format === 'epub') {
        const suffix = format === true ? '.pdf' : '.epub';
        const file = entries.get(id + suffix);
        if (!file || file.dir) throw Error('The original document is unavailable.');
        const bytes = await fileBytes(access, epoch, file, signal);
        const blob = new Blob([bytes], { type: 'application/octet-stream' });
        bytes.fill(0);
        return blob;
      }
      const descriptor = entries.get(id + '.content');
      if (!descriptor || descriptor.dir) throw Error('The native document is incomplete.');
      const members = [];
      let total = 0;
      for (const e of documentMembers.get(id) ?? []) {
        const top = e.path.split('/', 1)[0];
        if (['.local', '.thumbnails', '.cache'].includes(top.slice(id.length))) continue;
        if (!e.dir) total += e.size;
        if (total > maxExport || members.length >= 65535)
          throw Error('This document is too large for an in-browser export.');
        members.push(e);
      }
      return storedZip<FileEntry>(members, (e) => fileBytes(access, epoch, e, signal));
    },
  };
  const ownTrash = new Set<string>();
  for (const [id, metadata] of verifiedMetadata) if (metadata.value.trash) ownTrash.add(id);
  const cached = { catalog, metadata: verifiedMetadata, ownTrash };
  catalogs.set(access, cached);
  return cached;
}

export function readLibrary(access: Access, signal?: AbortSignal) {
  return withWebChanges(access, signal, async () => {
    const { catalog: base, ownTrash } = await signedLibrary(access, signal);
    return { base, ownTrash };
  });
}
