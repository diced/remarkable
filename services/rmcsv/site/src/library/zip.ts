// Native .rmdoc archives use standard ZIP files; write uncompressed, UTF-8 members.
const crcTable = Uint32Array.from({ length: 256 }, (_, i) => {
  let x = i;
  for (let j = 0; j < 8; j++) x = (x >>> 1) ^ (x & 1 ? 0xedb88320 : 0);
  return x >>> 0;
});
function crc32(bytes: Uint8Array) {
  let crc = 0xffffffff;
  for (let i = 0; i < bytes.length; i++) crc = (crc >>> 8) ^ crcTable[(crc ^ bytes[i]) & 255];
  return (crc ^ 0xffffffff) >>> 0;
}
function header(size: number, signature: number) {
  const data = new DataView(new ArrayBuffer(size));
  data.setUint32(0, signature, true);
  return data;
}

type ZipDirectory = { path: string; dir: true };

export async function storedZip<T extends { path: string; dir?: false }>(
  files: readonly (T | ZipDirectory)[],
  readFile: (file: T, index: number) => Promise<Uint8Array<ArrayBuffer>>,
): Promise<Blob> {
  const encoder = new TextEncoder();
  const local: Blob[] = [];
  const central: BlobPart[] = [];
  let offset = 0,
    directorySize = 0;
  const empty = new Uint8Array();
  for (const [index, file] of files.entries()) {
    const bytes = file.dir ? empty : await readFile(file, index);
    const name = encoder.encode(file.dir ? file.path + '/' : file.path),
      size = bytes.length,
      crc = crc32(bytes);
    const fileHeader = header(30, 0x04034b50),
      directory = header(46, 0x02014b50);
    directory.setUint16(4, 20, true);
    for (const [record, base] of [
      [fileHeader, 0],
      [directory, 2],
    ] as const) {
      record.setUint16(4 + base, 20, true);
      record.setUint16(6 + base, 0x800, true); // UTF-8 filenames.
      record.setUint16(12 + base, 0x21, true); // 1 January 1980.
      record.setUint32(14 + base, crc, true);
      record.setUint32(18 + base, size, true);
      record.setUint32(22 + base, size, true);
      record.setUint16(26 + base, name.length, true);
    }
    if (file.dir) directory.setUint32(38, 0x10, true); // DOS directory attribute.
    directory.setUint32(42, offset, true);
    // Blob takes a snapshot, so each verified plaintext buffer can be released
    // before the next member is read. The final Blob combines immutable parts.
    local.push(new Blob([fileHeader.buffer, name, bytes]));
    bytes.fill(0);
    central.push(directory.buffer, name);
    offset += 30 + name.length + size;
    directorySize += 46 + name.length;
  }
  const end = header(22, 0x06054b50);
  end.setUint16(8, files.length, true);
  end.setUint16(10, files.length, true);
  end.setUint32(12, directorySize, true);
  end.setUint32(16, offset, true);
  return new Blob([...local, ...central, end.buffer], { type: 'application/octet-stream' });
}
