import type { PDFDocumentLoadingTask } from 'pdfjs-dist';
import { openPDFData } from '../render/pdfData';
import { waitForSignal } from '../lib/waitForSignal';

export interface OutputPage {
  source: string;
  page: number;
  half?: 'left' | 'right';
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
          const preview = await new Promise<Blob>((resolve, reject) =>
            canvas.toBlob(
              (blob) => (blob ? resolve(blob) : reject(new Error('Could not preview this page.'))),
              'image/png',
            ),
          );
          signal.throwIfAborted();
          return preview;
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

// Set transferInputs when whole source buffers can be consumed by the worker.
export async function buildPDF(
  sources: ReadonlyMap<string, Blob | Uint8Array>,
  pages: OutputPage[],
  signal: AbortSignal,
  transferInputs = false,
): Promise<Blob> {
  signal.throwIfAborted();
  const worker = new Worker(new URL('./pdfTools.worker.ts', import.meta.url), { type: 'module' });
  let cancel: (() => void) | undefined;
  try {
    return await new Promise<Blob>((resolve, reject) => {
      cancel = () => reject(signal.reason);
      signal.addEventListener('abort', cancel, { once: true });
      worker.onmessage = ({ data }: MessageEvent<Blob | { error: string }>) => {
        if (data instanceof Blob) resolve(data);
        else reject(new Error(data.error));
      };
      worker.onerror = () => reject(new Error('Could not assemble the PDF.'));
      worker.onmessageerror = () => reject(new Error('Could not receive the assembled PDF.'));
      const inputs = new Map<string, Blob | Uint8Array>();
      const transfer = new Set<ArrayBuffer>();
      for (const [id, bytes] of sources) {
        if (bytes instanceof Blob) {
          inputs.set(id, bytes);
          continue;
        }
        const whole = bytes.buffer instanceof ArrayBuffer && bytes.byteLength === bytes.buffer.byteLength;
        const input = whole ? bytes : new Uint8Array(bytes);
        inputs.set(id, input);
        if (transferInputs || !whole) transfer.add(input.buffer as ArrayBuffer);
      }
      worker.postMessage({ sources: inputs, pages }, [...transfer]);
    });
  } finally {
    if (cancel) signal.removeEventListener('abort', cancel);
    worker.terminate();
  }
}
