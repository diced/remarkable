// PDF.js can leave a load pending when its transport is destroyed during startup.
export function waitForPDF<T>(pending: Promise<T>, signal: AbortSignal): Promise<T> {
  let cancel: () => void;
  const canceled = new Promise<never>((_, reject) => {
    cancel = () => reject(signal.reason);
    if (signal.aborted) cancel();
    else signal.addEventListener('abort', cancel, { once: true });
  });
  return Promise.race([canceled, pending]).finally(() => signal.removeEventListener('abort', cancel));
}
