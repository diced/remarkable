import { useLayoutEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';

import { Button } from '@/components/ui/button';
import { saveDownload, shareableFile } from '../library/download';

type Action = 'share' | 'download' | 'cancel';
type Prompt = { filename: string; offerShare: boolean; choose: (action: Action) => void };

export const exportMessages = {
  shared: 'File shared.',
  downloaded: 'Download started.',
  cancelled: 'Export cancelled.',
};

function ExportReadyDialog({ filename, offerShare, choose }: Prompt) {
  const dialog = useRef<HTMLDialogElement>(null);
  useLayoutEffect(() => {
    const element = dialog.current!;
    element.showModal();
    return () => element.close();
  }, []);
  return createPortal(
    <dialog
      ref={dialog}
      aria-label='Export ready'
      className='fixed inset-0 m-auto w-[min(25rem,90vw)] rounded-lg border border-border bg-card p-5 text-foreground backdrop:bg-black/35'
      onCancel={(event) => {
        event.preventDefault();
        choose('cancel');
      }}
    >
      <h2 className='text-lg font-semibold'>{offerShare ? 'Export ready' : 'Sharing unavailable'}</h2>
      <p className='my-3 wrap-anywhere text-sm'>{filename}</p>
      <div className='flex flex-wrap justify-end gap-2'>
        <Button type='button' variant='ghost' onClick={() => choose('cancel')}>
          Cancel
        </Button>
        <Button type='button' variant={offerShare ? 'outline' : 'default'} onClick={() => choose('download')}>
          Download
        </Button>
        {offerShare && (
          <Button type='button' onClick={() => choose('share')}>
            Share file
          </Button>
        )}
      </div>
    </dialog>,
    document.body,
  );
}

export function useFileExport() {
  const [prompt, setPrompt] = useState<Prompt | null>(null);

  function ask(filename: string, offerShare: boolean, signal: AbortSignal) {
    signal.throwIfAborted();
    return new Promise<Action>((resolve) => {
      const cancel = () => choose('cancel');
      function choose(action: Action) {
        signal.removeEventListener('abort', cancel);
        setPrompt(null);
        resolve(action);
      }
      signal.addEventListener('abort', cancel, { once: true });
      setPrompt({ filename, offerShare, choose });
    });
  }

  async function exportFile(
    blob: Blob,
    filename: string,
    signal: AbortSignal,
    requireCurrent: () => Promise<void>,
  ): Promise<keyof typeof exportMessages> {
    signal.throwIfAborted();
    const file = shareableFile(blob, filename);
    let action: Action = file ? 'share' : 'download';
    // Rendering can outlast Safari's transient activation. Reuse the finished file on the next tap.
    let freshTap = file !== null && navigator.userActivation?.isActive === false;
    if (freshTap) action = await ask(filename, true, signal);
    while (action !== 'cancel') {
      await requireCurrent();
      signal.throwIfAborted();
      if (action === 'download' || !file) {
        saveDownload(blob, filename);
        return 'downloaded';
      }
      try {
        await navigator.share({ files: [file] });
        signal.throwIfAborted();
        return 'shared';
      } catch (error) {
        signal.throwIfAborted();
        if (error instanceof Error && error.name === 'AbortError') break;
        const retry = !freshTap && error instanceof Error && error.name === 'NotAllowedError';
        action = await ask(filename, retry, signal);
        freshTap = true;
      }
    }
    signal.throwIfAborted();
    return 'cancelled';
  }

  return { exportFile, shareDialog: prompt && <ExportReadyDialog {...prompt} /> };
}
