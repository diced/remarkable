import type { Access } from '../protocol/types';
import { hex, relayURL } from '../protocol/transport';
import type { SubmitChange, LibraryChange } from './types';
const encoder = new TextEncoder();
const maxUpload = 64 << 20;
const label = 'rmcsv/v2/proposal';

export function saveLibraryPDF(submit: SubmitChange, file: File, parent: string, signal: AbortSignal) {
  return submit(
    { action: 'upload', format: 'pdf', name: file.name.replace(/\.pdf$/i, '') || 'Document', parent },
    file,
    signal,
  );
}
export async function sendChange(
  access: Access,
  base: string,
  change: LibraryChange,
  file: Blob | undefined,
  signal: AbortSignal,
  requireCurrent: () => void | Promise<void>,
): Promise<string> {
  signal.throwIfAborted();
  await requireCurrent();
  signal.throwIfAborted();
  if ((change.action === 'upload') !== Boolean(file)) throw Error('An upload requires a file.');
  if (file && (file.size === 0 || file.size > maxUpload))
    throw Error('Choose a file between 1 byte and 64 MiB.');
  const header = encoder.encode(JSON.stringify({ ...change, version: 1, base }));
  if (header.length > 8192) throw Error('The change details are too long.');
  const id = hex(crypto.getRandomValues(new Uint8Array(32)));
  const salt = crypto.getRandomValues(new Uint8Array(32)),
    iv = crypto.getRandomValues(new Uint8Array(12));
  const key = await crypto.subtle.deriveKey(
    { name: 'HKDF', hash: 'SHA-256', salt, info: encoder.encode(label) },
    access.key,
    { name: 'AES-GCM', length: 256 },
    false,
    ['encrypt'],
  );
  signal.throwIfAborted();
  const plaintext = new Uint8Array(4 + header.length + (file?.size ?? 0));
  let box: ArrayBuffer;
  try {
    new DataView(plaintext.buffer).setUint32(0, header.length);
    plaintext.set(header, 4);
    if (file) {
      const bytes = new Uint8Array(await file.arrayBuffer());
      try {
        signal.throwIfAborted();
        plaintext.set(bytes, 4 + header.length);
      } finally {
        bytes.fill(0);
      }
    }
    box = await crypto.subtle.encrypt(
      { name: 'AES-GCM', iv, additionalData: encoder.encode(label + '\0' + access.vault + '\0' + id) },
      key,
      plaintext,
    );
  } finally {
    header.fill(0);
    plaintext.fill(0);
  }
  signal.throwIfAborted();
  await requireCurrent();
  signal.throwIfAborted();
  const response = await fetch(relayURL(access.url) + '/v2/vaults/' + access.vault + '/proposals/' + id, {
    method: 'PUT',
    body: new Blob([salt, iv, box], { type: 'application/octet-stream' }),
    headers: { Authorization: 'Bearer ' + access.readToken },
    signal: AbortSignal.any([signal, AbortSignal.timeout(180000)]),
    credentials: 'omit',
    redirect: 'error',
    referrerPolicy: 'no-referrer',
    cache: 'no-store',
  });
  if (response.status === 429)
    throw Error('The tablet inbox is full. Review pending changes on the tablet and try again.');
  if (response.status !== 204) throw Error('The storage service could not accept the encrypted change.');
  return id;
}
