import { parsePages } from '../export/selection';
import { base64 } from '../lib/base64';
import type { Library, LibraryDocument } from '../library/types';
import { chatAutoProof, chatCapability } from '../protocol/chatCapability';
import { hex } from '../protocol/transport';
import { isRecord, type Access } from '../protocol/types';

type ShareMode = 'catalog' | 'organize';
type Sharing = { auto: boolean; all: boolean };
type Share = Sharing & {
  mode: ShareMode;
  connection: string;
  expires: number;
  updated?: number;
  preparing?: boolean;
  canRecheck?: boolean;
  inventoryPending?: boolean;
};
export type ChatGPTConnection = Share | { mode: 'pdf' | 'create'; expires?: number };
export type Approval = Sharing & { mode: 'create' | ShareMode; days: 0 | 30 | 90 | 365 };
export type PageChoice = { doc: LibraryDocument; pages: string };
export type ShareRequest = {
  grant: Approval | Share;
  library: Library;
  selections: PageChoice[];
  progress: (message: string, sending?: boolean) => void;
};

const utf8 = new TextEncoder();
const maxBytes = 16 << 20;
export const maxPages = 60;

export function readConnection(status: unknown): ChatGPTConnection | null {
  if (!isRecord(status) || status.connected !== true) return null;
  const { mode, expires, connection, updated } = status;
  // Older servers only returned a boolean and granted PDF uploads.
  if (mode === undefined) return { mode: 'pdf' };
  if (typeof expires === 'number' && Number.isSafeInteger(expires) && expires >= 0) {
    if (mode === 'create' || mode === 'pdf') return { mode, expires };
    if (
      (mode === 'catalog' || mode === 'organize') &&
      typeof connection === 'string' &&
      /^[0-9a-f]{64}$/.test(connection)
    )
      return {
        mode,
        connection,
        expires,
        updated: typeof updated === 'number' ? updated : undefined,
        auto: status.auto === true || status.all === true,
        all: status.all === true,
        preparing: status.preparing === true,
        canRecheck: status.all === true && status.canRecheck === true && status.preparing !== true,
        inventoryPending: status.all === true && status.inventoryPending === true,
      };
  }
  throw Error('Invalid ChatGPT connection.');
}

export function checkShareUpdate(status: number, recheck = false) {
  if (status === 204) return;
  if (status === 409)
    throw Error(
      'The ChatGPT connection changed or expired. Check the account menu. If Manage ChatGPT is missing, reconnect from ChatGPT.',
    );
  if (recheck)
    throw Error('Could not request a recheck. Reopen ChatGPT settings to verify the current share.');
  throw Error('Could not update the catalog. Reopen ChatGPT settings and try again.');
}

// Pending edits replace affected document objects. Keep only signed documents
// whose entire path is still visible and unchanged in this browser.
export function shareableDocuments(signed: Library['docs'], current: Library['docs']) {
  const visible = new Map<string, LibraryDocument>();
  function available(doc: LibraryDocument): boolean {
    if (visible.has(doc.id)) return true;
    if (doc.trash || doc.inheritedTrash || current.get(doc.id) !== doc) return false;
    const parent = signed.get(doc.parent);
    if (parent && !available(parent)) return false;
    visible.set(doc.id, doc);
    return true;
  }
  for (const doc of signed.values()) available(doc);
  return visible;
}

// A new signed head recreates document objects. The library preserves a
// version only for identical files. A parent rename can still change the path.
export function refreshPageChoices(available: Library['docs'], choices: PageChoice[]) {
  return choices.map((choice) => {
    const { doc } = choice;
    const current = available.get(doc.id);
    if (
      !current ||
      current === doc ||
      !doc.version ||
      current.version !== doc.version ||
      current.kind !== doc.kind ||
      current.title !== doc.title ||
      current.parent !== doc.parent ||
      current.folder !== doc.folder
    )
      return choice;
    return { ...choice, doc: current };
  });
}

export function canSharePages(library: Library, doc: LibraryDocument) {
  return (
    doc.kind === 'notebook' ||
    doc.kind === 'pdf' ||
    (doc.kind === 'epub' && library.files(doc.id).includes(doc.id + '.pdf'))
  );
}

async function jpeg(canvas: HTMLCanvasElement) {
  for (const quality of [0.84, 0.65]) {
    const image = await new Promise<Blob | null>((resolve) => canvas.toBlob(resolve, 'image/jpeg', quality));
    if (!image || image.type !== 'image/jpeg') throw Error('This browser could not save a JPEG page.');
    if (image.size <= 1 << 20) return base64(new Uint8Array(await image.arrayBuffer()));
  }
  throw Error('This page exceeds 1 MiB. Remove it from the selection.');
}

type Sheet = { number: number; jpeg: string; id?: string };
type Entry = Pick<LibraryDocument, 'id' | 'title' | 'parent' | 'folder' | 'kind' | 'modified' | 'pinned'> & {
  pages?: Sheet[];
  pageCount?: number;
};

async function snapshot(docs: Library['docs'], request: ShareRequest, signal: AbortSignal) {
  const { library, grant, progress } = request;
  // Whole-library access is prepared by the tablet. Never render all files in the browser.
  const selections = grant.all ? [] : request.selections;
  if (docs.size > 10_000) throw Error('ChatGPT can search up to 10,000 library items.');
  const entries = new Map<string, Entry>();
  let bytes = 0;
  function checkSize(size: number) {
    if (size > maxBytes) throw Error('The shared catalog exceeds 16 MiB. Select fewer pages.');
  }
  for (const { id, title, parent, folder, kind, modified, pinned } of docs.values()) {
    const entry = { id, title, parent, folder, kind, modified, pinned };
    bytes += utf8.encode(JSON.stringify(entry)).length;
    checkSize(bytes);
    entries.set(id, entry);
  }
  let count = 0;
  for (const { doc, pages } of selections) {
    signal.throwIfAborted();
    const entry = entries.get(doc.id);
    if (!entry || docs.get(doc.id) !== doc || !canSharePages(library, doc) || entry.pages)
      throw Error('The selected document changed. Remove it and choose it again.');
    progress('Opening ' + doc.title + '…');
    const { openDocument } = await import('../render/pages');
    const reader = await openDocument(library, doc, signal);
    try {
      const selected = parsePages(pages, reader.pages.length);
      if (typeof selected === 'string') throw Error(doc.title + ' — ' + selected);
      if (!selected.size) throw Error('Choose at least one page in ' + doc.title + '.');
      count += selected.size;
      if (count > maxPages) throw Error('Choose up to ' + maxPages + ' pages across all documents.');
      entry.pageCount = reader.pages.length;
      entry.pages = [];
      for (const number of selected) {
        signal.throwIfAborted();
        progress('Preparing ' + doc.title + ', page ' + number + '…');
        const { canvas, preview } = await reader.render(number - 1, 1280, signal);
        try {
          if (preview)
            throw Error('Only a saved preview is available for page ' + number + ' of ' + doc.title + '.');
          const data = await jpeg(canvas);
          bytes += data.length;
          checkSize(bytes);
          const page: Sheet = { number, jpeg: data };
          if (grant.auto) page.id = reader.pages[number - 1].id;
          entry.pages.push(page);
        } finally {
          canvas.width = 0;
        }
      }
    } finally {
      reader.close();
    }
  }
  signal.throwIfAborted();
  const json = {
    base: library.head.signature,
    created: Date.now(),
    documents: Array.from(entries.values()),
    ...(grant.all && { all: true }),
  };
  const plaintext = utf8.encode(JSON.stringify(json));
  checkSize(plaintext.length);
  return plaintext;
}

async function seal(
  plaintext: Uint8Array<ArrayBuffer>,
  capability: Uint8Array,
  vault: string,
  connection: string,
) {
  const label = utf8.encode('rmcsv/v2/chatgpt/snapshot-key');
  const input = new Uint8Array([...label, ...capability]);
  const hash = await crypto.subtle.digest('SHA-256', input);
  input.fill(0);
  const key = await crypto.subtle.importKey('raw', hash, 'AES-GCM', false, ['encrypt']);
  new Uint8Array(hash).fill(0);
  const iv = crypto.getRandomValues(new Uint8Array(12));
  const additionalData = utf8.encode('rmcsv/v2/chatgpt/snapshot/' + vault + '/' + connection);
  const ciphertext = await crypto.subtle.encrypt({ name: 'AES-GCM', iv, additionalData }, key, plaintext);
  const sealed = new Uint8Array(iv.length + ciphertext.byteLength);
  sealed.set(iv);
  sealed.set(new Uint8Array(ciphertext), iv.length);
  return sealed;
}

export async function prepareShare(
  owner: Access,
  docs: Library['docs'],
  request: ShareRequest,
  signal: AbortSignal,
) {
  const { grant } = request;
  const approving = 'days' in grant;
  if (!approving && grant.all && grant.canRecheck) {
    signal.throwIfAborted();
    return { connection: grant.connection, recheck: true };
  }
  const connection = approving ? hex(crypto.getRandomValues(new Uint8Array(32))) : grant.connection;
  const expires = approving
    ? grant.days
      ? Math.floor(Date.now() / 1000) + grant.days * 86400
      : 0
    : grant.expires;
  const { mode } = grant;
  if (mode === 'create') return { connection, expires, mode };
  const plaintext = await snapshot(docs, request, signal);
  const capability = await chatCapability(owner, mode, connection, expires);
  try {
    const sealed = await seal(plaintext, capability, owner.vault, connection);
    const payload = {
      connection,
      snapshot: base64(sealed),
      ...(grant.all && { all: true }),
      ...((grant.auto || grant.all) && {
        autoProof: hex(await chatAutoProof(owner, mode, connection, expires, sealed)),
      }),
    };
    return approving ? { ...payload, expires, mode, capability: hex(capability) } : payload;
  } finally {
    capability.fill(0);
    plaintext.fill(0);
  }
}
