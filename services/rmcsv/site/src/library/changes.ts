import { base64 } from '../lib/base64';
import { waitForSignal } from '../lib/waitForSignal';
import type { Access } from '../protocol/types';
import { isRecord } from '../protocol/types';
import { exactKeys, verifyMcpEdit } from '../protocol/mcpAuthorization';
import { fetchRelay, hex, parseJSON, readBytes, relayURL } from '../protocol/transport';
import type { SubmitChange, LibraryChange } from './types';

const encoder = new TextEncoder();
const maxUpload = 64 << 20;
const maxQueueBytes = 512 << 20;
export const maxChanges = 32;
const maxHeader = 8192;
const maxOverhead = 64 + maxHeader;
const label = 'rmcsv/v2/proposal';
const mcpPrefix = encoder.encode('rmcsv-mcp-v1');
const identifier = /^[a-f0-9]{64}$/;
const uuid = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;
export type PendingChange = {
  id: string;
  change: LibraryChange;
  base: string;
  created: number | null;
  dependsOn: string[];
  // Only the tablet and readers can resolve a hosted creation's folder path.
  mcpFolder?: string;
  mcpExpires?: number;
};
type IndexEntry = { id: string; conflict?: boolean; preview?: string };

export function saveLibraryPDF(submit: SubmitChange, file: File, parent: string, signal: AbortSignal) {
  return submit(
    { action: 'upload', format: 'pdf', name: file.name.replace(/\.pdf$/i, '') || 'Document', parent },
    file,
    signal,
  );
}

function endpoint(access: Access, suffix: string) {
  return relayURL(access.url) + '/v2/vaults/' + access.vault + '/proposals/' + suffix;
}
function cryptParameters(access: Access, id: string, context: string, iv: Uint8Array<ArrayBuffer>) {
  return { name: 'AES-GCM', iv, additionalData: encoder.encode(context + '\0' + access.vault + '\0' + id) };
}
function keyFor(access: Access, context: string, salt: Uint8Array<ArrayBuffer>, usage: KeyUsage) {
  return crypto.subtle.deriveKey(
    { name: 'HKDF', hash: 'SHA-256', salt, info: encoder.encode(context) },
    access.key,
    { name: 'AES-GCM', length: 256 },
    false,
    [usage],
  );
}
async function seal(
  access: Access,
  id: string,
  context: string,
  header: Uint8Array<ArrayBuffer>,
  signal: AbortSignal,
  file?: Blob,
) {
  const salt = crypto.getRandomValues(new Uint8Array(32));
  const iv = crypto.getRandomValues(new Uint8Array(12));
  const key = await keyFor(access, context, salt, 'encrypt');
  signal.throwIfAborted();
  const prefix = new Uint8Array(4 + header.length);
  new DataView(prefix.buffer).setUint32(0, header.length);
  prefix.set(header, 4);
  // Combine the selected file with its header before reading it into memory.
  let plain = prefix;
  try {
    if (file) {
      plain = new Uint8Array(await new Blob([prefix, file]).arrayBuffer());
      signal.throwIfAborted();
    }
    const box = await crypto.subtle.encrypt(cryptParameters(access, id, context, iv), key, plain);
    signal.throwIfAborted();
    return new Blob([salt, iv, box], { type: 'application/octet-stream' });
  } finally {
    plain.fill(0);
    if (file) prefix.fill(0);
  }
}

function readAction(v: Record<string, unknown>): LibraryChange {
  const { action, parent, document, name, format, favorite } = v;
  const parentOK = parent === '' || (typeof parent === 'string' && uuid.test(parent));
  const targetOK = typeof document === 'string' && uuid.test(document);
  const nameOK = typeof name === 'string' && !!name.trim() && encoder.encode(name).length <= 1024;
  switch (action) {
    case 'upload':
      if (parentOK && nameOK && (format === 'pdf' || format === 'epub' || format === 'rmdoc'))
        return { action, parent, name, format };
      break;
    case 'folder':
      if (parentOK && nameOK) return { action, parent, name };
      break;
    case 'rename':
      if (targetOK && nameOK) return { action, document, name };
      break;
    case 'move':
    case 'restore':
      if (targetOK && parentOK) return { action, document, parent };
      break;
    case 'favorite':
      if (targetOK && typeof favorite === 'boolean') return { action, document, favorite };
      break;
    case 'trash':
      if (targetOK) return { action, document };
  }
  throw Error('Invalid encrypted library change.');
}
async function openProposal(access: Access, id: string, bytes: Uint8Array<ArrayBuffer>, preview: boolean) {
  const context = preview ? label + '-preview' : label;
  const key = await keyFor(access, context, bytes.subarray(0, 32), 'decrypt');
  return new Uint8Array(
    await crypto.subtle.decrypt(
      cryptParameters(access, id, context, bytes.subarray(32, 44)),
      key,
      bytes.subarray(44),
    ),
  );
}

function validName(name: string) {
  return !!name.trim() && encoder.encode(name).length <= 512 && !/[/\\\p{Cc}]/u.test(name);
}

// Go emits compact JSON with HTML escaping. Comparing against the source
// prevents a repeated key from being silently dropped by JSON.parse.
function unambiguousHeader(header: Record<string, unknown>, raw: Uint8Array<ArrayBuffer>) {
  const source = new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(raw);
  const encoded = JSON.stringify(header);
  return (
    source === encoded ||
    source ===
      encoded.replace(/[<>&\u2028\u2029]/g, (c) => '\\u' + c.charCodeAt(0).toString(16).padStart(4, '0'))
  );
}

async function validateMcp(
  access: Access,
  entry: PendingChange,
  header: Record<string, unknown>,
  raw: Uint8Array<ArrayBuffer>,
) {
  const invalid = Error('Invalid encrypted ChatGPT change.');
  const base = atob(entry.base);
  if (
    !unambiguousHeader(header, raw) ||
    base.length !== 64 ||
    btoa(base) !== entry.base ||
    (entry.created !== null && entry.created < 0)
  )
    throw invalid;
  const common = ['version', 'base', 'action'];
  if (entry.created !== null) common.push('created');
  const c = entry.change;
  if ('name' in c && !validName(c.name)) throw invalid;
  if (c.action === 'folder' || c.action === 'upload') {
    if (c.parent !== '') throw invalid;
    if (c.action === 'upload') {
      if (c.format !== 'pdf' && c.format !== 'epub') throw invalid;
      common.push('format');
    }
    if (header.folder !== undefined) common.push('folder');
    const folder = header.folder === undefined ? '' : header.folder;
    if (
      !exactKeys(header, ...common, 'name', 'parent') ||
      typeof folder !== 'string' ||
      encoder.encode(folder).length > 2048
    )
      throw invalid;
    const parts = folder ? folder.split('/') : [];
    if (parts.length > 128 || parts.some((name) => !validName(name) || name === '.' || name === '..'))
      throw Error('Invalid destination folder.');
    entry.mcpFolder = folder;
    return;
  }
  // An HPKE recipient alone grants no permission to alter existing files.
  if (c.action !== 'rename' && c.action !== 'favorite' && c.action !== 'move') throw invalid;
  const field = c.action === 'rename' ? 'name' : c.action === 'move' ? 'parent' : 'favorite';
  if (!exactKeys(header, ...common, 'document', field, 'authorization')) throw invalid;
  entry.mcpExpires = await verifyMcpEdit(access, entry.id, header);
}

async function open(
  access: Access,
  id: string,
  bytes: Uint8Array<ArrayBuffer>,
  preview: boolean,
  keepFile: boolean,
) {
  if (bytes.length < 64) throw Error('Incomplete encrypted library change.');
  const mcp = mcpPrefix.every((b, i) => bytes[i] === b);
  let plain: Uint8Array<ArrayBuffer>;
  if (mcp) {
    const { openMcpUpload } = await import('../protocol/mcp');
    plain = await openMcpUpload(access, id, bytes.subarray(mcpPrefix.length), preview);
  } else {
    plain = await openProposal(access, id, bytes, preview);
  }
  try {
    const n = new DataView(plain.buffer).getUint32(0);
    if (!n || n > maxHeader || n > plain.length - 4) throw Error('Invalid encrypted library change.');
    const v = parseJSON(plain.subarray(4, 4 + n));
    if (
      !isRecord(v) ||
      v.version !== 1 ||
      typeof v.base !== 'string' ||
      (v.created !== undefined &&
        (typeof v.created !== 'number' ||
          !Number.isSafeInteger(v.created) ||
          !Number.isFinite(new Date(v.created).getTime()))) ||
      (v.dependsOn !== undefined &&
        (!Array.isArray(v.dependsOn) ||
          v.dependsOn.length > maxChanges ||
          !v.dependsOn.every((key) => typeof key === 'string' && identifier.test(key))))
    ) {
      throw Error('Invalid encrypted library change.');
    }
    const payload = plain.subarray(4 + n);
    if (
      preview || v.action !== 'upload' ? payload.length !== 0 : !payload.length || payload.length > maxUpload
    ) {
      throw Error('Invalid library upload.');
    }
    const change: PendingChange = {
      id,
      change: readAction(v),
      base: v.base,
      created: typeof v.created === 'number' ? v.created : null,
      dependsOn: (v.dependsOn ?? []) as string[],
    };
    if (mcp) {
      await validateMcp(access, change, v, plain.subarray(4, 4 + n));
      if (!preview && v.action === 'upload' && v.format === 'pdf') {
        const decode = new TextDecoder();
        if (
          !decode.decode(payload.subarray(0, 1024)).includes('%PDF-') ||
          !decode.decode(payload.subarray(-65536)).includes('%%EOF')
        )
          throw Error('Incomplete PDF upload.');
      }
    }
    return { entry: change, file: keepFile && payload.length ? new Blob([payload]) : undefined };
  } finally {
    plain.fill(0);
  }
}

export async function getChangeIndex(access: Access, signal?: AbortSignal): Promise<IndexEntry[] | null> {
  const res = await fetchRelay(endpoint(access, 'index'), access.readToken, {}, signal);
  // Older relays only expose the publisher's inbox. Their signed catalog is still readable.
  if (res.status === 404 || res.status === 405) return null;
  if (!res.ok) throw Error('Could not load web changes.');
  const values = parseJSON(await readBytes(res, 1 << 20));
  const seen = new Set<string>();
  if (
    !Array.isArray(values) ||
    values.length > maxChanges ||
    !values.every((v) => {
      if (
        !isRecord(v) ||
        typeof v.id !== 'string' ||
        !identifier.test(v.id) ||
        seen.has(v.id) ||
        (v.preview !== undefined && (typeof v.preview !== 'string' || v.preview.length > 12000)) ||
        (v.conflict !== undefined && typeof v.conflict !== 'boolean')
      )
        return false;
      seen.add(v.id);
      return true;
    })
  )
    throw Error('Invalid library change index.');
  return values as IndexEntry[];
}

export async function getChange(access: Access, item: IndexEntry, keepFile: boolean, signal?: AbortSignal) {
  if (item.preview && !keepFile) {
    const encrypted = Uint8Array.from(atob(item.preview), (c) => c.charCodeAt(0));
    return open(access, item.id, encrypted, true, false);
  }
  const res = await fetchRelay(endpoint(access, item.id), access.readToken, {}, signal);
  if (res.status === 404) return null; // Incorporated into a signed revision since the list was read.
  if (!res.ok) throw Error('Could not open the encrypted library change.');
  return open(access, item.id, await readBytes(res, maxUpload + maxOverhead), false, keepFile);
}

export async function dismissConflict(access: Access, id: string, signal: AbortSignal) {
  const res = await fetchRelay(endpoint(access, id), access.readToken, { method: 'DELETE' }, signal);
  if (res.status !== 204 && res.status !== 404) throw Error('Could not dismiss the sync conflict.');
}

async function validateChange(change: LibraryChange, file?: Blob) {
  if ((change.action === 'upload') !== Boolean(file)) throw Error('An upload requires a file.');
  if (file && (!file.size || file.size > maxUpload)) throw Error('Choose a file between 1 byte and 64 MiB.');
  if ('name' in change && !validName(change.name))
    throw Error('Choose a name without slashes or control characters, up to 512 UTF-8 bytes.');
  if (file && change.action === 'upload' && change.format === 'pdf') {
    const [first, last] = await Promise.all([file.slice(0, 1024).text(), file.slice(-65536).text()]);
    if (!first.includes('%PDF-') || !last.includes('%%EOF')) throw Error('Choose a complete PDF file.');
  }
}

export async function prepareUploads(files: File[], parent: string, room: number, signal: AbortSignal) {
  if (files.length > room) {
    if (!room) throw Error('The change queue is full. Wait for the tablet to sync.');
    throw Error(`Choose up to ${room} ${room === 1 ? 'file' : 'files'} or wait for the tablet to sync.`);
  }
  if (files.reduce((sum, file) => sum + file.size + maxOverhead, 0) > maxQueueBytes)
    throw Error('Choose a smaller batch. The sync queue holds 512 MiB including file details.');
  const batch: { change: LibraryChange; file: File }[] = [];
  for (const file of files) {
    signal.throwIfAborted();
    const format = /\.([^.]+)$/.exec(file.name)?.[1].toLowerCase();
    if (format !== 'pdf' && format !== 'epub' && format !== 'rmdoc')
      throw Error(`Cannot upload “${file.name}”. Choose a PDF, EPUB, or .rmdoc file.`);
    const name = file.name.slice(0, -format.length - 1) || 'Document';
    const change: LibraryChange = { action: 'upload', format, parent, name };
    // Check the whole selection before sending the first file. The actual send
    // still validates the bytes, since a selected file can change on disk.
    if (files.length > 1) {
      try {
        await validateChange(change, file);
      } catch (error) {
        const why = error instanceof Error ? error.message : 'Could not read this file.';
        throw Error(`Cannot upload “${file.name}”. ${why}`);
      }
    }
    batch.push({ change, file });
  }
  return batch;
}

export async function sendChange(
  access: Access,
  base: string,
  change: LibraryChange,
  file: Blob | undefined,
  dependsOn: string[],
  signal: AbortSignal,
  requireCurrent: () => void | Promise<void>,
): Promise<PendingChange> {
  signal.throwIfAborted();
  await requireCurrent();
  signal.throwIfAborted();
  await validateChange(change, file);
  signal.throwIfAborted();
  const created = Date.now();
  const header = encoder.encode(
    JSON.stringify({ ...change, version: 1, base, created, ...(dependsOn.length ? { dependsOn } : {}) }),
  );
  if (header.length > maxHeader) throw Error('The change details are too long.');
  const id = hex(crypto.getRandomValues(new Uint8Array(32)));
  const [body, encryptedPreview] = await Promise.all([
    seal(access, id, label, header, signal, file),
    seal(access, id, label + '-preview', header, signal),
  ]);
  const preview = base64(new Uint8Array(await encryptedPreview.arrayBuffer()));
  const put = () =>
    fetch(endpoint(access, id), {
      method: 'PUT',
      body,
      headers: { Authorization: 'Bearer ' + access.readToken, 'X-Rmcsv-Change-Preview': preview },
      signal: AbortSignal.any([signal, AbortSignal.timeout(180000)]),
      credentials: 'omit',
      redirect: 'error',
      referrerPolicy: 'no-referrer',
      cache: 'no-store',
    });
  const saved = { id, change, base, created, dependsOn };
  let uncertain = false;
  let retryDelay = 1000;
  for (let attempt = 0; attempt < 2; attempt++) {
    if (attempt) await waitForSignal(new Promise<void>((resolve) => setTimeout(resolve, retryDelay)), signal);
    await requireCurrent();
    signal.throwIfAborted();
    let response: Response;
    try {
      response = await put();
    } catch (error) {
      signal.throwIfAborted();
      if (!(error instanceof TypeError || (error instanceof Error && error.name === 'TimeoutError')))
        throw error;
      uncertain = true;
      continue; // The relay can commit a PUT before its response is interrupted.
    }
    if (response.status === 204) return saved;
    if (response.status >= 500) {
      uncertain = true;
      // The relay returns 503 while all upload slots are busy. Retrying the
      // same ciphertext immediately would usually hit the same busy slot.
      const seconds = Number(response.headers.get('Retry-After'));
      if (seconds > 10) break;
      if (seconds > 0) retryDelay = seconds * 1000;
      continue;
    }
    if (uncertain) break;
    if (response.status === 429)
      throw Error('The library has too many pending changes. Try again after the tablet syncs.');
    throw Error('The storage service could not save this change.');
  }
  // A proxy can lose both replies. Confirm our encrypted receipt before reporting an unknown outcome.
  await requireCurrent();
  signal.throwIfAborted();
  const index = await getChangeIndex(access, signal).catch(() => null);
  signal.throwIfAborted();
  if (index?.some((row) => row.id === id && row.preview === preview)) return saved;
  throw Error('Could not confirm this save. Refresh your library to see whether it arrived.');
}
