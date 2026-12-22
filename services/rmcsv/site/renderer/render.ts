import { isRecord } from '../src/protocol/types';
import type { RenderRequest } from './pages';

// The relay bounds stdin and the lifetime of this single-use process. A path
// in the manifest is only a lookup key for the bytes immediately following it.
function manifest(header: Buffer): RenderRequest {
  const request: unknown = JSON.parse(header.toString('utf8'));
  if (!isRecord(request)) throw Error();
  const { id, files, action = 'render' } = request;
  const width = action === 'render' ? (request.width ?? 1440) : 1440;
  const paths = request.paths ?? [];
  const pages = request.pages ?? [];
  if (
    typeof id !== 'string' ||
    !/^[a-zA-Z0-9_-]{1,120}$/.test(id) ||
    !Array.isArray(pages) ||
    (action !== 'render' && action !== 'text' && action !== 'pdf') ||
    typeof width !== 'number' ||
    !Number.isInteger(width) ||
    width < 128 ||
    width > 3072 ||
    (action === 'render' && (pages.length < 1 || pages.length > 48)) ||
    pages.length > 20_000 ||
    pages.some((page) => !Number.isSafeInteger(page) || page < 1) ||
    !Array.isArray(paths) ||
    paths.some(
      (path) => typeof path !== 'string' || (!path.startsWith(id + '.') && !path.startsWith(id + '/')),
    ) ||
    !Array.isArray(files)
  )
    throw Error();
  const data = new Map<string, Uint8Array<ArrayBuffer>>();
  let remaining = 256 << 20;
  for (const file of files) {
    if (!isRecord(file)) throw Error();
    const { path, size } = file;
    if (
      typeof path !== 'string' ||
      (!path.startsWith(id + '.') && !path.startsWith(id + '/')) ||
      data.has(path) ||
      typeof size !== 'number' ||
      !Number.isSafeInteger(size) ||
      size < 0 ||
      size > remaining
    )
      throw Error();
    data.set(path, new Uint8Array(size));
    remaining -= size;
  }
  return {
    id,
    pages: pages as number[],
    data,
    paths: [...new Set<string>([...paths, ...data.keys()])],
    action,
    width,
  };
}

// Read into independent buffers. PDF.js takes ownership of its original, so
// no other scene or file may share the PDF's backing store.
async function input() {
  const header: Buffer[] = [];
  let length = 0;
  let request: ReturnType<typeof manifest> | undefined;
  let files: Uint8Array[] = [];
  let index = 0,
    offset = 0;
  for await (let chunk of process.stdin) {
    if (!request) {
      const end = chunk.indexOf(10);
      const part = end === -1 ? chunk : chunk.subarray(0, end);
      length += part.length;
      if (length > 16 << 20) throw Error();
      header.push(part);
      if (end === -1) continue;
      request = manifest(Buffer.concat(header));
      files = [...request.data.values()].filter((file) => file.length);
      chunk = chunk.subarray(end + 1);
    }
    while (chunk.length) {
      const file = files[index];
      if (!file) throw Error();
      const n = Math.min(chunk.length, file.length - offset);
      file.set(chunk.subarray(0, n), offset);
      chunk = chunk.subarray(n);
      offset += n;
      if (offset === file.length) {
        index++;
        offset = 0;
      }
    }
  }
  if (!request || index !== files.length) throw Error();
  return request;
}

// Keep dependency diagnostics (including text from a document) off the wire.
console.log = console.warn = console.info = console.error = () => {};
process.env.DISABLE_SYSTEM_FONTS_LOAD = '1';
try {
  const request = await input();
  const { render } = await import('./pages');
  const output = await render(request);
  // Avoid duplicating large PDF buffers as two or three base64 strings.
  if ('pdf' in output) {
    process.stdout.write(
      '{"count":' + output.count + ',"warnings":' + JSON.stringify(output.warnings) + ',"pdf":"',
    );
    process.stdout.write(output.pdf.toString('base64'));
    process.stdout.write('"}');
  } else process.stdout.write(JSON.stringify(output));
} catch {
  process.exitCode = 1;
}
