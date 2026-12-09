import { exportDocument } from '../export/documentExport';
import type { Library } from '../library/types';

import { buildPDF, type OutputPage } from './pdfToolsEngine';
import { fullCrop, type SourceGroup, type Page } from './editorModel';

export async function assemblePDF(
  output: Page[],
  groups: SourceGroup[],
  library: Library,
  setStatus: (s: string) => void,
  signal: AbortSignal,
) {
  const warnings = new Set<string>();
  const data = new Map<string, Blob>();
  const remapped = new Map<string, { source: string; number: (original: number) => number }>();
  for (const group of groups) {
    signal.throwIfAborted();
    if ('file' in group.source) {
      data.set(group.id, group.source.file);
      continue;
    }
    const book = group.source.doc;
    setStatus('Preparing ' + book.name);
    const numbers = [...new Set(group.pages.map((page) => page.page))].sort((a, b) => a - b);
    const result = await exportDocument(library, book.entry, book.book, 'pdf', numbers, signal);
    data.set(group.id, result.blob);
    for (const warning of result.warnings) warnings.add(warning);
    const compact = new Map(numbers.map((n, i) => [n, i + 1]));
    for (const key of group.keys) remapped.set(key, { source: group.id, number: (n) => compact.get(n)! });
  }
  setStatus('Building PDF');
  const plan: OutputPage[] = output.map((p) => {
    const location = remapped.get(p.source);
    return {
      source: location?.source ?? p.source,
      page: location?.number(p.page) ?? p.page,
      note: p.note,
      crop: p.bounds || p.crop ? fullCrop(p, p.crop) : undefined,
    };
  });
  const blob = await buildPDF(data, plan, signal);
  signal.throwIfAborted();
  const result = { pages: output, blob, warnings: [...warnings] };
  return result;
}
