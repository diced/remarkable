import {
  ZStream,
  zlibInflateInit2,
  zlibInflate,
  zlibInflateEnd,
  Z_STREAM_END,
  Z_OK,
  Z_BUF_ERROR,
  Z_NO_FLUSH,
} from 'pako';
import {
  maxFrame,
  checkSize,
  type DecodeRequest,
  type DecodedScreen,
  type ScreenTile,
} from './screenProtocol';

export function decodeScreen({ frame, width, height }: DecodeRequest): DecodedScreen {
  const header = new DataView(frame);
  if (
    header.byteLength < 7 ||
    header.getUint8(0) !== 0 ||
    header.byteLength - 7 !== header.getUint32(3) ||
    header.byteLength === 7 ||
    header.byteLength - 7 > maxFrame
  )
    throw new Error('Invalid screen update size.');
  checkSize(width, height);
  const stream = new ZStream();
  if (zlibInflateInit2(stream, 15) !== Z_OK) throw new Error('Could not start the screen decoder.');
  stream.input = new Uint8Array(frame, 7);
  stream.avail_in = stream.input.length;
  function read(output: Uint8Array<ArrayBuffer>) {
    stream.output = output;
    stream.next_out = 0;
    stream.avail_out = output.length;
    const status = zlibInflate(stream, Z_NO_FLUSH);
    if (status !== Z_OK && status !== Z_STREAM_END && status !== Z_BUF_ERROR)
      throw new Error('Damaged compressed screen update.');
    return status;
  }
  function readExact(output: Uint8Array<ArrayBuffer>) {
    read(output);
    if (stream.avail_out) throw new Error('Incomplete screen rectangle.');
  }

  try {
    const tiles: ScreenTile[] = [];
    const descriptor = new Uint8Array(12);
    const rect = new DataView(descriptor.buffer);
    const count = header.getUint16(1);
    for (let i = 0; i < count; i++) {
      readExact(descriptor);
      const x = rect.getUint16(0),
        y = rect.getUint16(2);
      const w = rect.getUint16(4),
        h = rect.getUint16(6),
        size = rect.getUint32(8);
      checkSize(w, h);
      if (size !== w * h * 2 || size > maxFrame - stream.total_out)
        throw new Error('Invalid screen rectangle size.');
      if (i === 0 && x === 0 && y === 0 && (w > width || h > height)) {
        width = w;
        height = h;
      }
      if (x + w > width || y + h > height) throw new Error('Screen rectangle outside the display.');

      const pixels = new Uint8ClampedArray(w * h * 4);
      // Inflate RGB565 into the second half of the RGBA buffer. Moving forward
      // keeps unread source pixels ahead of the destination, even on a full display.
      const packed = new Uint8Array(pixels.buffer, size, size);
      readExact(packed);
      for (let src = 0, dst = 0; src < size; src += 2, dst += 4) {
        const word = packed[src] | (packed[src + 1] << 8);
        const r = word >>> 11,
          g = (word >>> 5) & 63,
          b = word & 31;
        pixels[dst] = (r << 3) | (r >>> 2);
        pixels[dst + 1] = (g << 2) | (g >>> 4);
        pixels[dst + 2] = (b << 3) | (b >>> 2);
        pixels[dst + 3] = 255;
      }
      tiles.push({ x, y, width: w, height: h, pixels });
    }

    // Native tablet frames can end inside a non-final DEFLATE block. Their
    // compressed byte length and rectangle records delimit the update. A final
    // block (zlib data_type bit 6) must still supply and pass its checksum.
    const status = read(new Uint8Array(1));
    if (stream.avail_in || !stream.avail_out) throw new Error('Unexpected data after the screen rectangles.');
    if (status !== Z_STREAM_END && stream.data_type & 64) throw new Error('Incomplete screen checksum.');
    if (count === 0 && status !== Z_STREAM_END) throw new Error('Empty screen update.');
    return { width, height, tiles };
  } finally {
    zlibInflateEnd(stream);
  }
}
