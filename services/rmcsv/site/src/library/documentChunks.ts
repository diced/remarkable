import { waitForSignal } from '../lib/waitForSignal';
import type { Access } from '../protocol/types';
import { batchEligible, get, objectBatchReader, objectBatchSize, readInParallel } from './relayReads';
import { fileBytes, type FileEntry } from './snapshotFiles';

type Bytes = Uint8Array<ArrayBuffer>;
type Transfer = {
  ids: string[];
  stop: AbortController;
  readers: number;
  bytes: Promise<Map<string, Bytes> | undefined>;
};
const budget = 24 << 20;

// One access session, including its subsequent signed revisions. Only immutable
// ciphertext is shared. Each reader verifies and opens its own plaintext buffer.
export class DocumentChunks {
  private readonly ready = new Map<string, Bytes>();
  private readonly pending = new Map<string, Transfer>();
  private readonly stop = new AbortController();
  private size = 0;

  constructor(private readonly access: Access) {}

  close() {
    this.stop.abort();
    this.ready.clear();
    this.pending.clear();
    this.size = 0;
  }

  private start(ids: string[], load: (signal: AbortSignal) => Transfer['bytes']) {
    const stop = new AbortController();
    const life = AbortSignal.any([this.stop.signal, stop.signal]);
    const work = { ids, stop, readers: 0, bytes: load(life) };
    for (const id of ids) this.pending.set(id, work);
    return work;
  }

  private async wait(work: Transfer, signal: AbortSignal) {
    work.readers++;
    try {
      return await waitForSignal(work.bytes, signal);
    } finally {
      if (--work.readers === 0) {
        for (const id of work.ids) {
          if (this.pending.get(id) === work) this.pending.delete(id);
        }
        if (signal.aborted) work.stop.abort();
      }
    }
  }

  private async chunk(id: string, limit: number, signal: AbortSignal): Promise<Bytes> {
    signal.throwIfAborted();
    const hit = this.ready.get(id);
    if (hit) {
      this.ready.delete(id);
      this.ready.set(id, hit);
      return hit;
    }
    const running = this.pending.get(id);
    if (running) {
      const result = await this.wait(running, signal);
      if (result) return result.get(id)!;
      // An older relay declined the batch. Other readers may have
      // started the individual GET while we were waking up.
      if (this.pending.get(id) === running) this.pending.delete(id);
      return this.chunk(id, limit, signal);
    }
    const work = this.start(
      [id],
      async (life) => new Map([[id, await get(this.access, '/objects/' + id, limit, life)]]),
    );
    return (await this.wait(work, signal))!.get(id)!;
  }

  // Keep at most one relay response of small encrypted scenes per open
  // document. The ordinary read path still authenticates every byte. This
  // window never enters the verified cache merely because a batch arrived.
  sceneReader(file: (name: string, purpose: 'prepare' | 'read') => FileEntry) {
    const batch = objectBatchReader(this.access);
    let window: Map<string, Bytes> | undefined;
    return {
      prepare: async (paths: string[], signal: AbortSignal) => {
        const life = AbortSignal.any([this.stop.signal, signal]);
        life.throwIfAborted();
        const work = new Set<Transfer>();
        const wanted = new Set<string>();
        const missing: FileEntry[] = [];
        for (const path of paths.slice(0, objectBatchSize)) {
          const entry = file(path, 'prepare');
          const id = entry.chunks[0];
          if (!batchEligible(entry) || this.ready.has(id)) continue;
          wanted.add(id);
          const existing = this.pending.get(id);
          if (existing) work.add(existing);
          else missing.push(entry);
        }
        if (missing.length > 1) {
          const ids = missing.map((e) => e.chunks[0]);
          work.add(
            this.start(ids, async (life) => {
              const bytes = await batch(missing, life);
              // Each retained chunk must own its buffer so the cache charges
              // only the bytes it keeps, even after the rest are evicted.
              if (bytes) for (const [id, slice] of bytes) bytes.set(id, slice.slice());
              return bytes;
            }),
          );
        }
        const jobs = [...work];
        const next = new Map<string, Bytes>();
        await readInParallel(jobs.length, jobs.length, life, async (index, s) => {
          const response = await this.wait(jobs[index], s);
          if (response) for (const [id, bytes] of response) if (wanted.has(id)) next.set(id, bytes);
        });
        life.throwIfAborted();
        window = next;
      },
      read: async (name: string, signal: AbortSignal) => this.read(file(name, 'read'), signal, window),
    };
  }

  async read(file: FileEntry, signal?: AbortSignal, window?: Map<string, Bytes>) {
    const life = signal ? AbortSignal.any([signal, this.stop.signal]) : this.stop.signal;
    // Do not retain a second copy of large originals. Coalesce in-flight
    // transfers regardless of size, including concurrent reads by the viewer.
    const staged = file.size <= budget ? new Map<string, Bytes>() : undefined;
    const bytes = await fileBytes(this.access, this.access.epoch, file, life, async (id, limit, s = life) => {
      const offered = window?.get(id);
      window?.delete(id);
      const chunk = staged?.get(id) ?? offered ?? (await this.chunk(id, limit, s));
      staged?.set(id, chunk);
      return chunk;
    });
    if (life.aborted) {
      bytes.fill(0);
      life.throwIfAborted();
    }
    // Publish only after every object, chunk length and the file hash passed.
    if (staged) {
      for (const [id, chunk] of staged) {
        if (this.ready.has(id)) continue;
        this.ready.set(id, chunk);
        this.size += chunk.byteLength;
      }
      while (this.size > budget || this.ready.size > 512) {
        const [id, chunk] = this.ready.entries().next().value!;
        this.ready.delete(id);
        this.size -= chunk.byteLength;
      }
    }
    return bytes;
  }
}
