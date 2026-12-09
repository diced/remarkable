export function fileStem(title: string) {
  return (
    title
      .replace(/[^\p{L}\p{N}\s_()-]/gu, '_')
      .trim()
      .slice(0, 100) || 'notebook'
  );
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
