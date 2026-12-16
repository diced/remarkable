import { useEffect, useRef, useState, type KeyboardEvent } from 'react';
import { ArrowLeft, Maximize2, RotateCw } from 'lucide-react';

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
  const { status, live, orientation, canvas, pen } = useScreenFrame(library, signal);
  const [rotate, setRotate] = useState(0);
  const [expanded, setExpanded] = useState(false);
  const stage = useRef<HTMLButtonElement>(null);
  const turn = (rotate + orientation / 90) % 4;
  const waiting = status === 'Waiting for tablet';

  useEffect(() => {
    if (live) return;
    const display = stage.current;
    if (!display || (!expanded && document.fullscreenElement !== display)) return;
    // Keep fullscreen through a quick reconnect, but never strand the viewer
    // on an empty display when the tablet has finished sharing.
    const timer = setTimeout(
      () => {
        setExpanded(false);
        if (document.fullscreenElement === display) void document.exitFullscreen().catch(() => {});
      },
      waiting ? 0 : 15_000,
    );
    return () => clearTimeout(timer);
  }, [live, waiting, expanded]);

  async function toggleFullscreen() {
    const display = stage.current;
    if (!display) return;
    if (expanded) {
      setExpanded(false);
      return;
    }
    if (document.fullscreenElement === display) {
      await document.exitFullscreen().catch(() => {});
      return;
    }
    if (!live) return;
    display.focus({ preventScroll: true });
    if (document.fullscreenEnabled) {
      try {
        await display.requestFullscreen({ navigationUI: 'hide' });
        return;
      } catch {
        // Some browsers restrict native fullscreen. The display can still fill the tab.
      }
    }
    if (display.isConnected) setExpanded(true);
  }

  function rotateScreen() {
    setRotate((r) => (r + 1) % 4);
  }

  function keys(event: KeyboardEvent<HTMLButtonElement>) {
    if (expanded && (event.key === 'Escape' || event.key === 'Tab')) {
      // The display is the only control in the expanded view.
      event.preventDefault();
      if (event.key === 'Escape') setExpanded(false);
      return;
    }
    if (
      event.defaultPrevented ||
      event.repeat ||
      event.ctrlKey ||
      event.metaKey ||
      event.altKey ||
      event.nativeEvent.isComposing
    )
      return;
    const key = event.key.toLowerCase();
    if (key === 'r' && live) rotateScreen();
    else if (key === 'f' && (live || expanded || document.fullscreenElement === stage.current))
      void toggleFullscreen();
    else return;
    event.preventDefault();
  }

  return (
    <section
      className='screen-view'
      data-expanded={expanded || undefined}
      role={expanded ? 'dialog' : undefined}
      aria-modal={expanded || undefined}
      aria-label='Screen Share'
    >
      <header
        hidden={expanded}
        className='flex items-center gap-2 border-b border-border bg-card px-2 py-1 sm:px-(--page-gutter)'
      >
        <Button
          variant='ghost'
          size='icon'
          type='button'
          onKeyDown={keys}
          autoFocus
          aria-label='Back to library'
          title='Back to library'
          onClick={onClose}
        >
          <ArrowLeft aria-hidden='true' />
        </Button>
        <h1 className='min-w-0 flex-1 text-sm font-medium'>
          Screen Share
          {live && <span className='ml-2 text-xs font-normal text-muted-foreground'>Live</span>}
        </h1>
        <Button
          variant='ghost'
          size='icon'
          type='button'
          onKeyDown={keys}
          aria-label='Rotate screen clockwise'
          aria-keyshortcuts='R'
          title='Rotate screen clockwise (R)'
          disabled={!live}
          onClick={rotateScreen}
        >
          <RotateCw aria-hidden='true' />
        </Button>
        <Button
          variant='outline'
          size='sm'
          type='button'
          onKeyDown={keys}
          aria-keyshortcuts='F'
          title='Fullscreen (F) · Esc or tap the display to exit'
          disabled={!live}
          onClick={toggleFullscreen}
        >
          <Maximize2 aria-hidden='true' /> Fullscreen
        </Button>
      </header>
      <button
        ref={stage}
        type='button'
        onKeyDown={keys}
        className='screen-stage'
        tabIndex={live || expanded ? 0 : -1}
        data-sideways={turn % 2 === 1 || undefined}
        aria-label='Toggle fullscreen for the live reMarkable display'
        aria-disabled={!live && !expanded}
        onClick={toggleFullscreen}
      >
        <span hidden={!live} className='screen-paper' style={{ transform: `rotate(${turn * 90}deg)` }}>
          <canvas ref={canvas} aria-label='Live reMarkable display' />
          <span ref={pen} className='screen-pen' hidden aria-hidden='true' />
        </span>
      </button>
      {!expanded && !live && (
        <output className='pointer-events-none relative col-start-1 row-start-2 max-w-md place-self-center px-4 text-center text-sm text-muted-foreground'>
          {waiting ? (
            <>
              On your reMarkable, open <strong>Quick Settings</strong> and tap <strong>Screen Share</strong>.
            </>
          ) : (
            status
          )}
        </output>
      )}
    </section>
  );
}
