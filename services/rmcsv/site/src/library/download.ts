export function fileStem(title: string) {
  return (
    title
      .normalize()
      .replace(/\.(pdf|epub|rmdoc)$/i, '')
      .replace(/\s+/gu, ' ')
      .replace(/[^\p{L}\p{M}\p{N} _()-]/gu, '_')
      .trim()
      .slice(0, 100) || 'notebook'
  );
}

// A Blob snapshots its bytes, so the original plaintext can be cleared immediately.
export function downloadBlob(bytes: Uint8Array, type: string) {
  try {
    return new Blob([bytes as Uint8Array<ArrayBuffer>], { type });
  } finally {
    bytes.fill(0);
  }
}

export function prefersFileSharing() {
  const { userAgent, maxTouchPoints } = navigator;
  return (
    typeof navigator.share === 'function' &&
    typeof navigator.canShare === 'function' &&
    (/iPad|iPhone|iPod/.test(userAgent) || (/Macintosh/.test(userAgent) && maxTouchPoints > 1))
  );
}

export function shareableFile(blob: Blob, filename: string) {
  if (!prefersFileSharing()) return null;
  // Original PDFs and EPUBs from the encrypted library may have a generic MIME type.
  const type = filename.endsWith('.pdf')
    ? 'application/pdf'
    : filename.endsWith('.epub')
      ? 'application/epub+zip'
      : blob.type;
  const file = new File([blob], filename, { type });
  return navigator.canShare({ files: [file] }) ? file : null;
}

export function saveDownload(blob: Blob, filename: string) {
  const url = URL.createObjectURL(blob);
  const link = document.createElement('a');
  try {
    link.href = url;
    link.download = filename;
    document.body.append(link);
    link.click();
  } finally {
    link.remove();
    setTimeout(() => URL.revokeObjectURL(url), 30_000);
  }
}
