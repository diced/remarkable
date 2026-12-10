// Stop waiting without canceling work that another consumer still needs.
export function waitForSignal<T>(pending: Promise<T>, signal: AbortSignal): Promise<T> {
  let cancel: () => void;
  const canceled = new Promise<never>((_, reject) => {
    cancel = () => reject(signal.reason);
    if (signal.aborted) cancel();
    else signal.addEventListener('abort', cancel, { once: true });
  });
  return Promise.race([canceled, pending]).finally(() => signal.removeEventListener('abort', cancel));
}
