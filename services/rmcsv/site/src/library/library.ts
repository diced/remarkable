import { earlierRevisions, get, objectBatchReader, objectBatchSize, readInParallel } from './relayReads';
import { verifyHead } from '../protocol/crypto';
import { parseJSON } from '../protocol/transport';
import { isRecord, readSignedHead } from '../protocol/types';
import type { Access, SignedHead } from '../protocol/types';
import type { SignedLibrary, LibraryDocument, SaveCheckpoint } from './types';
import { withWebChanges } from './pending';
import { downloadBlob } from './download';
import { storedZip } from './zip';
import { DocumentChunks } from './documentChunks';
import {
  chunkSize,
  fileBytes,
  maxExport,
  readManifest,
  archiveFileReader,
  type FileEntry,
  type Entry,
} from './snapshotFiles';

export { LibraryKeyError } from './snapshotFiles';

const uuidRE = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;
type Metadata = Pick<
  LibraryDocument,
  'title' | 'parent' | 'modified' | 'pinned' | 'trash' | 'lastOpenedPage'
> & {
  isFolder: boolean;
};
type CachedMetadata = { chunk: string | undefined; hash: string; size: number; value: Metadata };
type CachedCatalog = {
  catalog: SignedLibrary;
  chunks: DocumentChunks;
  members: ReadonlyMap<string, readonly Entry[]>;
  metadata: ReadonlyMap<string, CachedMetadata>;
  ownTrash: ReadonlySet<string>;
};

// Reuse verified catalogs only within the access session that opened them.
const catalogs = new WeakMap<Access, CachedCatalog>();

export function releaseDocumentCache(access: Access) {
  catalogs.get(access)?.chunks.close();
  catalogs.delete(access);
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

function assignFolders(docs: Map<string, LibraryDocument>) {
  const locations = new Map<string, { folder: string; trash: boolean }>();
  for (const doc of docs.values()) {
    let location = locations.get(doc.parent);
    if (!location) {
      const names: string[] = [];
      let trash = false;
      for (let parent = docs.get(doc.parent); parent; parent = docs.get(parent.parent)) {
        // The depth limit also rejects cycles before publishing a catalog.
        if (names.length >= 128 || parent.kind !== 'folder') throw Error('Invalid folder hierarchy.');
        names.push(parent.title);
        trash ||= parent.trash;
      }
      location = { folder: names.reverse().join('/'), trash };
      locations.set(doc.parent, location);
    }
    doc.folder = location.folder;
    doc.inheritedTrash = location.trash && !doc.trash;
    doc.trash ||= location.trash;
  }
}

async function loadDocuments(
  access: Access,
  epoch: number,
  version: string,
  entries: ReadonlyMap<string, Entry>,
  previousMetadata: ReadonlyMap<string, CachedMetadata> | undefined,
  signal?: AbortSignal,
) {
  const metadata: FileEntry[] = [];
  const verifiedMetadata = new Map<string, CachedMetadata>();
  const missing: FileEntry[] = [];
  for (const e of entries.values()) {
    if (!e.path.endsWith('.metadata') || !uuidRE.test(e.path.slice(0, -9))) continue;
    if (e.dir || e.size > chunkSize) throw Error('Invalid native metadata file.');
    metadata.push(e);
    const id = e.path.slice(0, -9);
    const record = previousMetadata?.get(id);
    if (record && record.chunk === e.chunks[0] && record.hash === e.hash && record.size === e.size)
      verifiedMetadata.set(id, record);
    else missing.push(e);
  }

  // Two overlapping batches hide relay latency. Each lane opens at most two
  // files at a time, including on older relays that only support single reads.
  const readBatch = objectBatchReader(access);
  const batches = Math.ceil(missing.length / objectBatchSize);
  await readInParallel(batches, 2, signal, async (batch, life) => {
    const start = batch * objectBatchSize;
    const files = missing.slice(start, start + objectBatchSize);
    const chunks = await readBatch(files, life);
    await readInParallel(files.length, 2, life, async (index, request) => {
      const e = files[index];
      const value = await readMetadata(access, epoch, e, request, chunks);
      verifiedMetadata.set(e.path.slice(0, -9), {
        chunk: e.chunks[0],
        hash: e.hash,
        size: e.size,
        value,
      });
    });
  });

  const docs = new Map<string, LibraryDocument>();
  for (const e of metadata) {
    const id = e.path.slice(0, -9);
    const { isFolder, title, ...fields } = verifiedMetadata.get(id)!.value;
    const kind = isFolder
      ? 'folder'
      : entries.has(id + '.epub')
        ? 'epub'
        : entries.has(id + '.pdf')
          ? 'pdf'
          : 'notebook';
    docs.set(id, { id, version, title: title || id, kind, ...fields, folder: '', inheritedTrash: false });
  }
  assignFolders(docs);

  return { docs, verifiedMetadata };
}

function screenViewer(access: Access): SignedLibrary['liveScreen'] {
  return async (signal, receive, active) => {
    const { openLiveScreen } = await import('../screen/liveStream');
    return openLiveScreen(access, signal, receive, active);
  };
}

// Both manifests are in verified path order. Only compare references within one access session.
function sameFiles(files: readonly Entry[], previous: readonly Entry[]) {
  return (
    files.length === previous.length &&
    files.every((file, i) => {
      const old = previous[i];
      if (old.path !== file.path) return false;
      if (file.dir || old.dir) return old.dir === file.dir;
      return (
        file.hash === old.hash &&
        file.size === old.size &&
        file.chunks.every((chunk, index) => chunk === old.chunks[index])
      );
    })
  );
}

async function signedLibrary(access: Access, signal?: AbortSignal): Promise<CachedCatalog> {
  const head = await authenticatedHead(access, signal);
  signal?.throwIfAborted();
  const previous = catalogs.get(access);
  if (previous?.catalog.head.signature === head.signature) return previous;
  const entries = await readManifest(access, head, signal);
  const epoch = access.epoch;
  const { docs, verifiedMetadata } = await loadDocuments(
    access,
    epoch,
    head.manifest,
    entries,
    previous?.metadata,
    signal,
  );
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
  if (previous) {
    for (const [id, files] of documentMembers) {
      const old = previous.members.get(id);
      if (old && sameFiles(files, old)) {
        docs.get(id)!.version = previous.catalog.docs.get(id)!.version;
      }
    }
  }
  const chunks = previous?.chunks ?? new DocumentChunks(access);
  function member(id: string, name: string, maxBytes: number) {
    if (!docs.has(id) || !belongsTo(id, name)) throw Error('This file is outside the selected document.');
    const file = entries.get(name);
    if (!file || file.dir || !Number.isSafeInteger(maxBytes) || maxBytes < 0 || file.size > maxBytes)
      throw Error('Document file is unavailable or too large.');
    return file;
  }
  const catalog: SignedLibrary = {
    // Screen Share belongs to the access grant and stays connected across notebook revisions.
    liveScreen: previous?.catalog.liveScreen ?? screenViewer(access),
    head,
    docs,
    files(id) {
      return (documentMembers.get(id) ?? []).filter((e) => !e.dir).map((e) => e.path);
    },
    sceneReader(id) {
      // Prefetch inspects the manifest and skips anything outside its small
      // batch limit. Reject oversized scenes at read time so that one sheet
      // can fall back to its tablet preview without failing the whole export.
      return chunks.sceneReader((name, purpose) =>
        member(id, name, purpose === 'prepare' ? Number.MAX_SAFE_INTEGER : 8 << 20),
      );
    },
    async readFile(id, name, maxBytes = maxExport, signal) {
      return chunks.read(member(id, name, maxBytes), signal);
    },
    async download(id, format, signal) {
      signal?.throwIfAborted();
      const doc = docs.get(id);
      if (!doc || doc.kind === 'folder') throw Error('Select a document.');
      if (format !== 'rmdoc') {
        const file = entries.get(id + '.' + format);
        if (!file || file.dir) throw Error('The original document is unavailable.');
        const bytes = await fileBytes(access, epoch, file, signal);
        return downloadBlob(bytes, format === 'pdf' ? 'application/pdf' : 'application/epub+zip');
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
      return storedZip<FileEntry>(members, archiveFileReader(access, epoch, members, signal));
    },
  };
  const ownTrash = new Set<string>();
  for (const [id, metadata] of verifiedMetadata) if (metadata.value.trash) ownTrash.add(id);
  const cached = { catalog, chunks, members: documentMembers, metadata: verifiedMetadata, ownTrash };
  catalogs.set(access, cached);
  return cached;
}

export function readLibrary(access: Access, signal?: AbortSignal, saveCheckpoint?: SaveCheckpoint) {
  return withWebChanges(access, signal, async () => {
    const { catalog: base, ownTrash } = await signedLibrary(access, signal);
    // Keep edits queued until the verified revision is durable. A failed
    // checkpoint must leave the current view and its edit baseline together.
    if (saveCheckpoint && (base.head.sequence !== access.checkpoint.sequence || access.grantFloor)) {
      signal?.throwIfAborted();
      await saveCheckpoint(base.head, async (checkpoint) => {
        // A sibling tab may have advanced the durable pin while we were
        // reading. Verify that exact branch before advancing past it.
        await authenticatedHead({ ...access, checkpoint }, signal, base.head);
        signal?.throwIfAborted();
      });
      signal?.throwIfAborted();
      access.checkpoint = base.head;
      delete access.grantFloor;
    }
    return { base, ownTrash };
  });
}
