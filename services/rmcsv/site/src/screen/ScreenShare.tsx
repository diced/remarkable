import { useRef, useState } from 'react';

import { Button } from '@/components/ui/button';

import type { Library } from '../library/types';

import { useScreenFrame } from './useScreenFrame';

import './screen.css';

export function ScreenShare({
  library,
  signal,
  onClose,
}: {
  library: Library;
  signal?: AbortSignal;
  onClose: () => void;
}) {
  const { status, image, live, orientation, canvas, pen } = useScreenFrame(library, signal);
  const [rotate, setRotate] = useState(0);
  const panel = useRef<HTMLElement>(null);
  return (
    <section
      className='mx-auto flex w-full max-w-6xl flex-col gap-4 bg-background p-4 text-foreground sm:p-6 fullscreen:h-full fullscreen:max-w-none'
      ref={panel}
      aria-label='Screen Share'
    >
      <header className='flex flex-wrap items-center justify-between gap-3'>
        <div>
          <h1 className='text-xl font-semibold'>Screen Share</h1>
          <output className='text-sm text-muted-foreground'>{status}</output>
        </div>
        <div className='flex flex-wrap gap-2'>
          <Button
            variant='outline'
            type='button'
            disabled={!image && !live}
            onClick={() => setRotate((r) => (r + 1) % 4)}
          >
            Rotate
          </Button>
          {document.fullscreenEnabled && (
            <Button
              variant='outline'
              type='button'
              onClick={() => {
                const action = document.fullscreenElement
                  ? document.exitFullscreen()
                  : panel.current?.requestFullscreen();
                void action?.catch(() => {});
              }}
            >
              Fullscreen
            </Button>
          )}
          <Button variant='outline' type='button' onClick={onClose}>
            Close
          </Button>
        </div>
      </header>
      <div hidden={!live && !image} className={'screen-stage turn-' + ((rotate + orientation / 90) % 4)}>
        <div className='screen-paper' hidden={!live}>
          <canvas ref={canvas} aria-label='Live reMarkable display' />
          <span ref={pen} className='screen-pen' hidden aria-hidden='true' />
        </div>
        {image && <img src={image} alt='Live reMarkable display' />}
      </div>
      {status === 'Waiting for tablet' && (
        <div className='grid min-h-48 place-content-center gap-2 rounded-lg border border-border bg-muted p-5 text-center'>
          <h2 className='font-semibold'>Share your tablet screen</h2>
          <p className='text-muted-foreground'>
            On your reMarkable, open Quick Settings and tap Screen Share. Tap it again to stop.
          </p>
        </div>
      )}
    </section>
  );
}
