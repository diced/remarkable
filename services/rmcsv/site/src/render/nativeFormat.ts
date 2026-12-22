// Companion fields to the remarkable-rm decoder. Capture attachment keys and scene
// dimensions follow the on-device v6 representation documented by rmlines-lib.
const utf8 = new TextDecoder('utf-8', { fatal: true });
const header = 'reMarkable .lines file, version=';
const invalid = () => Error('Invalid native page data.');

class Cursor {
  private readonly view: DataView;
  offset = 0;
  constructor(readonly data: Uint8Array) {
    this.view = new DataView(data.buffer, data.byteOffset, data.byteLength);
  }
  skip(length: number) {
    if (length < 0 || length > this.data.length - this.offset) throw invalid();
    this.offset += length;
  }
  take(length: number) {
    this.skip(length);
    return this.data.subarray(this.offset - length, this.offset);
  }
  byte() {
    this.skip(1);
    return this.data[this.offset - 1];
  }
  int() {
    this.skip(4);
    return this.view.getUint32(this.offset - 4, true);
  }
  float() {
    this.take(4);
    return this.view.getFloat32(this.offset - 4, true);
  }
  double() {
    this.take(8);
    return this.view.getFloat64(this.offset - 8, true);
  }
  variable() {
    let value = 0;
    for (let shift = 0; shift <= 49; shift += 7) {
      const byte = this.byte();
      value += (byte & 127) * 2 ** shift;
      if (byte < 128 && Number.isSafeInteger(value)) return value;
    }
    throw invalid();
  }
  tag() {
    return this.data[this.offset];
  }
  expect(tag: number) {
    if (this.variable() !== tag) throw invalid();
  }
  id(tag: number) {
    this.expect(tag);
    return this.byte() + ':' + this.variable();
  }
  sub(tag: number) {
    this.expect(tag);
    return new Cursor(this.take(this.int()));
  }
}

function join(parts: Uint8Array[]): Uint8Array<ArrayBuffer> {
  const result = new Uint8Array(parts.reduce((n, p) => n + p.length, 0));
  let offset = 0;
  for (const part of parts) {
    result.set(part, offset);
    offset += part.length;
  }
  return result;
}

function u32(n: number) {
  return Uint8Array.of(n, n >>> 8, n >>> 16, n >>> 24);
}

function sub(tag: number, bytes: Uint8Array) {
  return join([Uint8Array.of(tag), u32(bytes.length), bytes]);
}

export type Vertex = { x: number; y: number; u: number; v: number };
export type Capture = { key: string; vertices: Vertex[] };
export interface NativeFormat {
  input: Uint8Array;
  captures: Capture[];
  names: Map<string, string>;
  warnings: Set<string>;
  width?: number;
  height?: number;
  backgroundVisible: boolean;
  documentVisible: boolean;
}

function readNames(body: Cursor, names: Map<string, string>) {
  const list = body.sub(0x1c);
  const count = list.variable();
  if (count > 2048) throw invalid();
  for (let i = 0; i < count; i++) {
    const row = list.sub(0x0c);
    const key = hexKey(row.take(16));
    const name = row.sub(0x1c);
    if (name.tag() === 0x1f) name.id(0x1f);
    const text = name.sub(0x2c);
    const length = text.variable();
    text.byte();
    if (length > 255) continue;
    const filename = utf8.decode(text.take(length));
    if (
      /^[^/\\:]{1,245}\.(png|jpe?g|webp)$/i.test(filename) &&
      !Array.from(filename).some((c) => c.charCodeAt(0) < 32) &&
      !filename.startsWith('.')
    )
      names.set(key, filename);
  }
}

function hexKey(bytes: Uint8Array) {
  return Array.from(bytes, (x) => x.toString(16).padStart(2, '0')).join('');
}

function imagePreamble(body: Cursor) {
  const parent = body.id(0x1f);
  const id = body.id(0x2f);
  body.id(0x3f);
  body.id(0x4f);
  body.expect(0x54);
  const deleted = body.int();
  return { parent, id, deleted };
}

function readCapture(body: Cursor): Capture {
  const value = body.sub(0x6c);
  if (value.byte() !== 7) throw invalid();
  const keyed = value.sub(0x1c);
  if (keyed.tag() === 0x1f) keyed.id(0x1f);
  const key = hexKey((keyed.tag() === 0x2c ? keyed.sub(0x2c) : keyed).take(16));
  if (value.tag() === 0x2f) value.id(0x2f);
  const points = value.sub(0x3c);
  if (points.variable() !== 16) throw invalid();
  const vertices = Array.from({ length: 4 }, () => ({
    x: points.float(),
    y: points.float(),
    u: points.float(),
    v: points.float(),
  }));
  if (vertices.some((v) => Object.values(v).some((n) => !Number.isFinite(n) || Math.abs(n) > 1_000_000)))
    throw invalid();
  return { key, vertices };
}

// Encode a private glyph placeholder so the normal CRDT walk preserves each image's
// parent, position in the layer, text anchor and visibility. Only its original
// preamble is reused. This transient representation never leaves the worker.
export const imageMarker = '\u0000rmcsv-capture:';
function capturePlaceholder(preamble: Uint8Array, index?: number) {
  const text = new TextEncoder().encode(index === undefined ? '' : imageMarker + index);
  const value = join([
    Uint8Array.of(1, 0x44, 0, 0, 0, 0),
    sub(0x5c, join([Uint8Array.of(text.length, 1), text])),
    sub(0x6c, Uint8Array.of(0)),
  ]);
  const data = join([preamble, sub(0x6c, value)]);
  return join([u32(data.length), Uint8Array.of(0, 1, 1, 3), data]);
}

type Stamp = { counter: number; author: number };
type Visibility = Stamp & { visible: boolean };
type PaperSize = Stamp & { width: number; height: number };
const unstamped = { counter: 0, author: 0 };

function stamp(value: Cursor): Stamp {
  value.expect(0x1f);
  return { author: value.byte(), counter: value.variable() };
}

function compare(a: Stamp, b: Stamp) {
  return a.counter - b.counter || a.author - b.author;
}

function readFlag(value: Cursor) {
  value.expect(0x21);
  const bit = value.byte();
  if (bit > 1 || value.offset !== value.data.length) throw invalid();
  return bit === 1;
}

// The scene decoder resolves newer layer writes, but cannot distinguish
// duplicate records from conflicting values with the exact same stamp.
function checkLayerVisibility(body: Cursor, writes: Map<string, boolean>) {
  const node = body.id(0x1f);
  body.sub(0x2c); // Layer label
  const value = body.sub(0x3c);
  const key = node + '/' + value.id(0x1f);
  const visible = readFlag(value);
  if (writes.has(key) && writes.get(key) !== visible) throw Error('Conflicting notebook layer visibility.');
  writes.set(key, visible);
}

function sceneInfo(body: Cursor, visibility: Map<number, Visibility>) {
  if (!body.data.length) throw invalid();
  let size: PaperSize | undefined,
    rank = 0;
  while (body.offset < body.data.length) {
    const start = body.offset,
      tag = body.variable();
    body.offset = start;
    if ((tag & 15) !== 12) throw invalid();
    let value = body.sub(tag);
    const index = tag >>> 4;
    if (index === 2 || index === 3) {
      // Scene-info writes may arrive out of order after a merge. The
      // counter, then author, decides visibility independently for each layer.
      const write = value.tag() === 0x1f ? stamp(value) : unstamped;
      const visible = readFlag(value);
      const old = visibility.get(index);
      if (!old || compare(write, old) > 0) visibility.set(index, { ...write, visible });
      else if (compare(write, old) === 0 && old.visible !== visible) throw invalid();
      continue;
    }
    // Within a record, prefer stamped, then fractional, then whole-unit size.
    if (index < rank || (index !== 5 && index !== 7 && index !== 8)) continue;
    const write = index === 8 ? stamp(value) : unstamped;
    if (index === 8) value = value.sub(0x2c);
    const width = index === 5 ? value.int() : value.double(),
      height = index === 5 ? value.int() : value.double();
    size = { ...write, width, height };
    rank = index;
  }
  if (size && size.width >= 100 && size.height >= 100 && size.width <= 32_768 && size.height <= 131_072)
    return size;
}

// Legacy pages have no typed text or visibility records. For search, validate
// the record lengths without copying or decoding any point arrays.
function legacy(data: Uint8Array, version: 3 | 5, textOnly: boolean) {
  const c = new Cursor(data);
  // Buffer.slice() aliases the input when the Node renderer reuses a scene.
  const h = Uint8Array.from(c.take(43));
  h[header.length] = 53;
  const parts: Uint8Array[] | null = textOnly ? null : [h];
  const layers = c.int();
  if (version === 3 && layers > 1024) throw invalid();
  parts?.push(u32(layers));
  for (let l = 0; l < layers; l++) {
    const count = c.int();
    if (version === 3 && count > 50_000) throw invalid();
    parts?.push(u32(count));
    for (let i = 0; i < count; i++) {
      // Version 3 omits the four reserved bytes present in version 5.
      if (parts) {
        const stroke = c.take(16),
          points = c.int();
        parts.push(stroke, u32(0), u32(points), c.take(points * 24));
      } else {
        c.skip(version === 3 ? 16 : 20);
        c.skip(c.int() * 24);
      }
    }
  }
  if (version === 3 && c.offset !== data.length) throw invalid();
  return parts ? join(parts) : new Uint8Array();
}

// Text requests pass only the original v6 root-text blocks to remarkable-rm.
// An empty input means the sheet has no typed content.
export function prepareNative(data: Uint8Array, mode: 'artwork' | 'text' = 'artwork'): NativeFormat {
  const version = utf8.decode(data.subarray(0, 43));
  const textOnly = mode === 'text';
  const out: NativeFormat = {
    input: data,
    captures: [],
    names: new Map(),
    warnings: new Set(),
    backgroundVisible: true,
    documentVisible: true,
  };
  if (version === header + '3          ' || version === header + '5          ') {
    const v = version[header.length] === '3' ? 3 : 5;
    if (v === 3 || textOnly) out.input = legacy(data, v, textOnly);
    return out;
  }
  if (version !== header + '6          ') throw Error('Unsupported native notebook format.');
  const c = new Cursor(data);
  const parts = [c.take(43)];
  const items = new Map<string, number[]>();
  const removed = new Map<string, Uint8Array>();
  const groups: { id: string; parent: string; target: string }[] = [];
  const visibility = new Map<number, Visibility>();
  const layerWrites = new Map<string, boolean>();
  let paper: PaperSize | undefined;
  let uncertain = false,
    blocks = 0,
    lines = 0,
    textSize = 0;
  let changed = false;
  while (c.offset < c.data.length) {
    if (++blocks > 75_000) throw Error('The native page contains too many objects.');
    const start = c.offset,
      size = c.int();
    c.skip(3);
    const type = c.byte();
    c.skip(size);
    // Bound expansion before asking the upstream decoder to allocate points or
    // expand text CRDT rows into one object per character.
    if (type === 5) lines += size;
    if (type === 7) textSize += size;
    if (lines > 4 * 1024 * 1024 || textSize > 384 * 1024)
      throw Error('The native page exceeds the rendering limit.');
    if (textOnly && type !== 7 && type !== 13) continue;
    let block = c.data.subarray(start, c.offset);
    const raw = block.subarray(8);
    if (type === 13) {
      try {
        const next = sceneInfo(new Cursor(raw), visibility);
        if (next && (!paper || compare(next, paper) >= 0)) paper = next;
      } catch {
        // A later readable record cannot establish whether a damaged write won.
        uncertain = true;
        out.warnings.add('The page background is hidden because its visibility could not be read.');
      }
    }
    if (textOnly) {
      if (type === 7) parts.push(block);
      continue;
    }
    const b = new Cursor(raw);
    if (type === 2) checkLayerVisibility(b, layerWrites);
    try {
      if (type === 14) readNames(b, out.names);
      if ([3, 4, 5, 6, 8, 15].includes(type)) {
        const { parent, id, deleted } = imagePreamble(b);
        if (type === 8 || deleted || b.tag() !== 0x6c) removed.set(id, raw.subarray(0, b.offset));
        else if (type === 4) {
          const ref = b.sub(0x6c);
          ref.byte();
          groups.push({ id, parent, target: ref.id(0x2f) });
        }
        const indices = items.get(id) ?? [];
        indices.push(parts.length);
        items.set(id, indices);
        if (type === 15 && !deleted && b.tag() === 0x6c) {
          if (out.captures.length >= 128) throw invalid();
          const preamble = raw.subarray(0, b.offset),
            capture = readCapture(b);
          block = capturePlaceholder(preamble, out.captures.length);
          out.captures.push(capture);
          changed = true;
        }
      } else if (![0, 1, 2, 7, 9, 10, 13, 14].includes(type)) {
        out.warnings.add('This page contains an unsupported scene object.');
      }
    } catch {
      out.warnings.add('Some native scene objects could not be read.');
    }
    parts.push(block);
  }
  if (paper) {
    out.width = paper.width;
    out.height = paper.height;
  }
  out.backgroundVisible = !uncertain && (visibility.get(2)?.visible ?? true);
  out.documentVisible = !uncertain && (visibility.get(3)?.visible ?? true);
  if (textOnly) {
    out.input = parts.length > 1 ? join(parts) : new Uint8Array();
    return out;
  }
  for (const [id, preamble] of removed) {
    const positions = items.get(id) ?? [];
    for (const index of positions) parts[index] = new Uint8Array();
    // Preserve the CRDT position that live neighbours can still reference.
    if (positions.length) parts[positions[0]] = capturePlaceholder(preamble);
    changed = true;
  }
  // A real scene is a tree. Multiple live references to one group could make
  // the recursive third-party decoder expand a small graph exponentially.
  const parents = new Map<string, string>();
  for (const { id, parent, target } of groups) {
    if (removed.has(id)) continue;
    if (parents.has(target)) throw invalid();
    parents.set(target, parent);
  }
  for (let parent of parents.values()) {
    for (let depth = 0; parents.has(parent); depth++) {
      if (depth >= 64) throw invalid();
      parent = parents.get(parent)!;
    }
  }
  if (changed) out.input = join(parts);
  return out;
}
