import type { ScreenProgress } from '../../library/types';
import { checkSize, maxFrame, type DecodeReply } from './screenProtocol';

export class ScreenFrames {
  private frame?: Uint8Array<ArrayBuffer>;
  private worker?: Worker;
  private pending?: (reason: Error) => void;
  private at = 0;
  private header?: Uint8Array<ArrayBuffer>;
  private display: 'opening' | 'sized' | 'live' = 'opening';

  constructor(
    private canvas: HTMLCanvasElement,
    private cursor: HTMLElement,
    private orient: (degrees: number) => void,
    private ready: () => void,
  ) {}

  get progress(): ScreenProgress {
    if (this.frame || this.header) return 'partial';
    return this.display === 'live' ? 'live' : 'waiting';
  }

  async receive(chunk: Uint8Array<ArrayBuffer>) {
    if (!chunk.length) return;
    if (this.header) {
      const first = new Uint8Array(this.header.length + chunk.length);
      first.set(this.header);
      first.set(chunk, this.header.length);
      chunk = first;
      this.header = undefined;
    }
    if (this.frame || chunk[0] === 0) {
      if (!this.frame) {
        if (chunk.length < 7) {
          this.header = chunk.slice();
          return;
        }
        const size = new DataView(chunk.buffer, chunk.byteOffset, chunk.byteLength).getUint32(3);
        if (!size || size > maxFrame) throw new Error('Invalid screen update size.');
        if (
          chunk.length === size + 7 &&
          chunk.byteOffset === 0 &&
          chunk.byteLength === chunk.buffer.byteLength
        ) {
          await this.draw(chunk);
          return;
        }
        this.frame = new Uint8Array(7 + size);
        this.at = 0;
      }
      if (chunk.length > this.frame.length - this.at) throw new Error('Invalid screen update length.');
      this.frame.set(chunk, this.at);
      this.at += chunk.length;
      if (this.at < this.frame.length) return;
      const frame = this.frame;
      this.frame = undefined;
      await this.draw(frame);
      return;
    }
    const view = new DataView(chunk.buffer, chunk.byteOffset, chunk.byteLength);
    if (
      (chunk[0] === 104 && chunk.length < 7) ||
      ((chunk[0] === 100 || chunk[0] === 102) && chunk.length < 5)
    )
      throw new Error('Incomplete screen control message.');
    switch (chunk[0]) {
      case 104: {
        const width = view.getUint16(3),
          height = view.getUint16(5);
        checkSize(width, height);
        // A new connection can reuse a canvas that still holds the last session.
        this.resize(width, height, this.display === 'opening');
        break;
      }
      case 100: {
        const x = view.getUint16(1),
          y = view.getUint16(3);
        this.cursor.hidden = (!x && !y) || x >= this.canvas.width || y >= this.canvas.height;
        if (this.cursor.hidden) break;
        this.cursor.style.left = (100 * x) / this.canvas.width + '%';
        this.cursor.style.top = (100 * y) / this.canvas.height + '%';
        break;
      }
      case 101:
        throw new Error('The tablet ended screen sharing.');
      case 102:
        this.orient((360 - (view.getUint32(1) % 360)) % 360);
        break;
    }
  }

  private resize(width: number, height: number, reset = false) {
    // Assigning even the same canvas dimensions erases earlier delta updates.
    if (!reset && width === this.canvas.width && height === this.canvas.height) return;
    this.display = 'sized';
    this.cursor.hidden = true;
    this.canvas.width = width;
    this.canvas.height = height;
    this.canvas.style.setProperty('--screen-aspect', String(width / height));
  }

  private async draw(frame: Uint8Array<ArrayBuffer>) {
    const grid = this.canvas.getContext('2d');
    if (!grid) throw new Error('This browser could not open the screen display.');
    const worker = (this.worker ??= new Worker(new URL('./screen-frame.worker.ts', import.meta.url), {
      type: 'module',
    }));
    // A suspended or crashed worker may never send an error. In relay mode a
    // pending decode also blocks the stream reader, including its next heartbeat.
    const timeout = setTimeout(() => this.pending?.(new Error('Screen decoder stalled.')), 8000);
    const reply = await new Promise<DecodeReply>((resolve, reject) => {
      this.pending = reject;
      worker.onmessage = (event: MessageEvent<DecodeReply>) => resolve(event.data);
      worker.onerror = () => reject(new Error('Could not run the screen decoder.'));
      worker.onmessageerror = () => reject(new Error('Could not receive the decoded screen.'));
      worker.postMessage({ frame: frame.buffer, width: this.canvas.width, height: this.canvas.height }, [
        frame.buffer,
      ]);
    }).finally(() => {
      clearTimeout(timeout);
      this.pending = undefined;
    });
    if (worker !== this.worker) return;
    if ('error' in reply) throw new Error(reply.error);
    this.resize(reply.width, reply.height);
    for (const tile of reply.tiles)
      grid.putImageData(new ImageData(tile.pixels, tile.width, tile.height), tile.x, tile.y);
    if (this.display === 'sized' && reply.tiles.length) {
      this.display = 'live';
      this.ready();
    }
  }

  dispose() {
    this.worker?.terminate();
    this.worker = undefined;
    this.pending?.(new Error('Screen sharing stopped.'));
    this.frame = undefined;
    this.header = undefined;
  }
}
