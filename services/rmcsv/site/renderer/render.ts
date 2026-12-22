import { isRecord } from '../src/protocol/types';
import type { RenderRequest } from './pages';

// The relay bounds stdin and the lifetime of this single-use process. A path
// in the manifest is only a lookup key for the bytes immediately following it.
function manifest(request: unknown, budget = { remaining: 256 << 20 }): RenderRequest {
  if (!isRecord(request)) throw Error();
  const { id, files, action = 'render' } = request;
  const width = action === 'render' ? (request.width ?? 1440) : 1440;
  const paths = request.paths ?? [];
  const pages = request.pages ?? [];
  const batchSize = request.batchSize;
  if (
    typeof id !== 'string' ||
    !/^[a-zA-Z0-9_-]{1,120}$/.test(id) ||
    !Array.isArray(pages) ||
    (action !== 'render' && action !== 'text' && action !== 'pdf' && action !== 'inspect') ||
    typeof width !== 'number' ||
    !Number.isInteger(width) ||
    width < 128 ||
    width > 3072 ||
    (action === 'render' && (pages.length < 1 || pages.length > 48)) ||
    (batchSize !== undefined &&
      (action !== 'render' ||
        typeof batchSize !== 'number' ||
        !Number.isInteger(batchSize) ||
        batchSize < pages.length ||
        batchSize > 48)) ||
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
      size > budget.remaining
    )
      throw Error();
    data.set(path, new Uint8Array(size));
    budget.remaining -= size;
  }
  return {
    id,
    pages: pages as number[],
    batchSize,
    binary: request.binary === true,
    data,
    paths: [...new Set<string>([...paths, ...data.keys()])],
    action,
    width,
  };
}

// Amortize startup for a single broad search over small native notebooks.
// Each manifest still resolves files in a private map, with no PDF, assets,
// OCR, tokens or file lookup outside the requested book.
function requests(header: Buffer) {
  const data: unknown = JSON.parse(header.toString('utf8'));
  if (!isRecord(data) || data.action !== 'notebooks') return [manifest(data)];
  const books = data.books;
  if (!Array.isArray(books) || books.length < 2 || books.length > 16) throw Error();
  const budget = { remaining: 16 << 20 };
  return books.map((book) => {
    const item = manifest(book, budget);
    if (item.action !== 'text' || item.pages.length || item.binary) throw Error();
    for (const path of item.data.keys())
      if (path !== item.id + '.content' && !path.endsWith('.rm')) throw Error();
    return item;
  });
}

// Read into independent buffers. PDF.js takes ownership of its original, so
// no other scene or file may share the PDF's backing store.
async function input() {
  const header: Buffer[] = [];
  let length = 0;
  let batch: RenderRequest[] | undefined;
  let files: Uint8Array[] = [];
  let index = 0,
    offset = 0;
  for await (let chunk of process.stdin) {
    if (!batch) {
      const end = chunk.indexOf(10);
      const part = end === -1 ? chunk : chunk.subarray(0, end);
      length += part.length;
      if (length > 16 << 20) throw Error();
      header.push(part);
      if (end === -1) continue;
      batch = requests(Buffer.concat(header));
      files = batch.flatMap((item) => [...item.data.values()].filter((file) => file.length));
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
  if (!batch || index !== files.length) throw Error();
  return batch;
}

// Keep dependency diagnostics (including text from a document) off the wire.
console.log = console.warn = console.info = console.error = () => {};
process.env.DISABLE_SYSTEM_FONTS_LOAD = '1';
async function run() {
  const batch = await input();
  if (batch.length > 1) {
    const { openBook } = await import('./pages');
    const { textPages } = await import('./text');
    let remaining = 16 << 20;
    const books: string[] = [];
    for (const request of batch) {
      const book = openBook(request);
      book.validate();
      const result = await textPages(book);
      const row = JSON.stringify(result);
      remaining -= Buffer.byteLength(row);
      // Retry separately if the shared output budget would hide content.
      if (remaining < 0 || result.truncated) throw Error();
      books.push(row);
    }
    process.stdout.write('{"count":' + books.length + ',"books":[' + books.join(',') + ']}');
    return;
  }
  const [request] = batch;
  const { render } = await import('./pages');
  const output = await render(request);
  // The combined service can read binary objects directly from the process
  // pipe. A small length header lets it allocate each output exactly once.
  // Existing CLI consumers still receive the original Base64 JSON.
  const buffers = 'pdf' in output ? [output.pdf] : 'images' in output ? output.images : undefined;
  if (request.binary && buffers) {
    const header = {
      count: output.count,
      warnings: output.warnings,
      pageWarnings: 'images' in output ? output.pageWarnings : undefined,
      lengths: buffers.map((b) => b.length),
      reduced: 'images' in output ? output.reduced : undefined,
    };
    process.stdout.write('RM1 ' + JSON.stringify(header) + '\n');
    for (const buffer of buffers) process.stdout.write(buffer);
  } else if ('pdf' in output) {
    process.stdout.write(
      '{"count":' + output.count + ',"warnings":' + JSON.stringify(output.warnings) + ',"pdf":"',
    );
    process.stdout.write(output.pdf.toString('base64'));
    process.stdout.write('"}');
  } else if ('images' in output) {
    process.stdout.write(
      JSON.stringify({
        count: output.count,
        images: output.images.map((image) => image.toString('base64')),
        warnings: output.warnings,
      }),
    );
  } else process.stdout.write(JSON.stringify(output));
}
try {
  await run();
} catch {
  process.exitCode = 1;
}
