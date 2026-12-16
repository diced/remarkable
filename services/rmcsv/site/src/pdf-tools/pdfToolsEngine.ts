import type { PDFDocumentLoadingTask } from 'pdfjs-dist';
import { snapshotPNG } from '../render/png';
import { openPDFData } from '../render/pdfData';
import { waitForSignal } from '../lib/waitForSignal';

export interface OutputPage {
  source: string;
  page: number;
  crop?: { top: number; right: number; bottom: number; left: number };
  note?: 'blank' | 'lined';
}

export interface LocalPDF {
  count: number;
  thumbnail(page: number, signal: AbortSignal): Promise<Blob>;
  dispose(): void;
}

export async function openLocalPDF(file: File, signal: AbortSignal): Promise<LocalPDF> {
  signal.throwIfAborted();
  if (file.size > 256 * 1024 * 1024) throw new Error('Choose a PDF smaller than 256 MiB.');
  let task: PDFDocumentLoadingTask | undefined;
  function dispose() {
    if (task) void task.destroy().catch(() => {});
    task = undefined;
  }
  try {
    const data = new Uint8Array(await file.arrayBuffer());
    signal.throwIfAborted();
    task = openPDFData(data);
    const documentPDF = await waitForSignal(task.promise, signal);
    const { info } = await waitForSignal(documentPDF.getMetadata(), signal);
    signal.throwIfAborted();
    if ('EncryptFilterName' in info && info.EncryptFilterName)
      throw new Error('Unlock the PDF before adding it.');
    if (
      ('IsAcroFormPresent' in info && info.IsAcroFormPresent) ||
      ('IsXFAPresent' in info && info.IsXFAPresent) ||
      ('IsSignaturesPresent' in info && info.IsSignaturesPresent)
    ) {
      throw new Error('Use a flattened copy of a signed PDF or editable form.');
    }
    if (documentPDF.numPages > 20000) throw new Error('A PDF can contain up to 20,000 pages.');
    return {
      count: documentPDF.numPages,
      dispose,
      async thumbnail(number, signal) {
        signal.throwIfAborted();
        const page = await waitForSignal(documentPDF.getPage(number), signal);
        signal.throwIfAborted();
        const natural = page.getViewport({ scale: 1 });
        const viewport = page.getViewport({ scale: 384 / Math.max(natural.width, natural.height) });
        const canvas = document.createElement('canvas');
        canvas.width = Math.max(1, Math.ceil(viewport.width));
        canvas.height = Math.max(1, Math.ceil(viewport.height));
        const render = page.render({ canvas, viewport });
        const cancel = () => render.cancel();
        signal.addEventListener('abort', cancel, { once: true });
        try {
          await render.promise;
          return await snapshotPNG(canvas, signal);
        } finally {
          signal.removeEventListener('abort', cancel);
          canvas.width = canvas.height = 0;
          page.cleanup();
        }
      },
    };
  } catch (error) {
    dispose();
    signal.throwIfAborted();
    if (error instanceof Error && error.name === 'PasswordException') {
      throw new Error('Unlock the PDF before adding it.');
    }
    throw error;
  }
}

export async function buildPDF(
  sources: ReadonlyMap<string, Blob>,
  pages: OutputPage[],
  signal: AbortSignal,
): Promise<Blob> {
  signal.throwIfAborted();
  const worker = new Worker(new URL('./pdfTools.worker.ts', import.meta.url), { type: 'module' });
  try {
    const result = new Promise<Blob>((resolve, reject) => {
      worker.onmessage = ({ data }: MessageEvent<Blob | { error: string }>) => {
        if (data instanceof Blob) resolve(data);
        else reject(new Error(data.error));
      };
      worker.onerror = () => reject(new Error('Could not assemble the PDF.'));
      worker.onmessageerror = () => reject(new Error('Could not receive the assembled PDF.'));
      worker.postMessage({ sources, pages });
    });
    return await waitForSignal(result, signal);
  } finally {
    worker.terminate();
  }
}
