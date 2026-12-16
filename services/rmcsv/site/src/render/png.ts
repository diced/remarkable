export async function snapshotPNG(canvas: HTMLCanvasElement, signal: AbortSignal) {
  signal.throwIfAborted();
  const blob = await new Promise<Blob>((resolve, reject) => {
    canvas.toBlob(
      (value) => (value ? resolve(value) : reject(Error('The browser could not encode this page.'))),
      'image/png',
    );
  });
  signal.throwIfAborted();
  return blob;
}

// Thumbnails and exports own a temporary surface. The viewer keeps its canvas to paint ink.
export async function takePNG(canvas: HTMLCanvasElement, signal: AbortSignal) {
  try {
    return await snapshotPNG(canvas, signal);
  } finally {
    canvas.width = canvas.height = 0;
  }
}

export async function withPDFBackground(svg: string, image: Blob, signal: AbortSignal) {
  signal.throwIfAborted();
  const url = await new Promise<string>((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () =>
      typeof reader.result === 'string' ? resolve(reader.result) : reject(Error('Invalid PDF page image.'));
    reader.onerror = () => reject(Error('Could not encode the PDF background.'));
    reader.readAsDataURL(image);
  });
  signal.throwIfAborted();
  // artwork() creates the root at (0, 0). Put the full sheet behind the native ink
  // without parsing and serializing every stroke and embedded image a second time.
  const start = svg.indexOf('>') + 1;
  if (!svg.startsWith('<svg ') || !start) throw Error('The page artwork could not be exported.');
  return (
    svg.slice(0, start) +
    '<image width="100%" height="100%" preserveAspectRatio="none" href="' +
    url +
    '"/>' +
    svg.slice(start)
  );
}
