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
  const remapped = new Map<string, Map<number, number>>();
  for (const group of groups) {
    signal.throwIfAborted();
    if ('file' in group.source) {
      data.set(group.id, group.source.file);
      continue;
    }
    const book = group.source.doc;
    setStatus('Preparing ' + book.name);
    const numbers = [...new Set(group.pages.map((page) => page.page))];
    // One notebook can be exported in the edited order directly. Repeated
    // backgrounds still need the usual link-target ordering before assembly.
    const originals = new Set<number>();
    const direct =
      groups.length === 1 &&
      numbers.length === output.length &&
      output.every((page, index) => {
        if (page.source !== group.id || page.page !== numbers[index] || page.note || page.bounds || page.crop)
          return false;
        const original = book.book.pages[page.page - 1]?.sourcePage;
        if (original == null) return true;
        if (originals.has(original)) return false;
        originals.add(original);
        return true;
      });
    if (!direct) numbers.sort((a, b) => a - b);
    const result = await exportDocument(library, book.entry, book.book, 'pdf', numbers, signal);
    signal.throwIfAborted();
    // Recovering from unsupported artwork can leave unused image resources.
    // Keep the worker's reachable-object copy for those exports.
    if (direct && !result.requiresAssembly && !result.warnings.length)
      return { pages: output, blob: result.blob, warnings: result.warnings };
    data.set(group.id, result.blob);
    for (const warning of result.warnings) warnings.add(warning);
    remapped.set(group.id, new Map(numbers.map((n, i) => [n, i + 1])));
  }
  setStatus('Building PDF');
  const plan: OutputPage[] = output.map((p) => {
    return {
      source: p.source,
      page: remapped.get(p.source)?.get(p.page) ?? p.page,
      note: p.note,
      crop: p.bounds || p.crop ? fullCrop(p, p.crop) : undefined,
    };
  });
  const blob = await buildPDF(data, plan, signal);
  signal.throwIfAborted();
  const result = { pages: output, blob, warnings: [...warnings] };
  return result;
}
