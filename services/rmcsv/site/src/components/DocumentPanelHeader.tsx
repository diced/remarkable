import type { ReactNode, Ref } from 'react';
import { ArrowLeft } from 'lucide-react';

import { Button } from './ui/button';

type Props = {
  title: string;
  documentName?: string;
  onBack: () => void;
  backRef?: Ref<HTMLButtonElement>;
  children?: ReactNode;
};

export function DocumentPanelHeader({ title, documentName, onBack, backRef, children }: Props) {
  return (
    <header className='flex min-h-11 shrink-0 items-center gap-2 border-b border-border px-(--export-gutter) py-1'>
      <Button
        variant='ghost'
        size='sm'
        ref={backRef}
        className='rounded-none border-e border-border pe-2'
        type='button'
        aria-label='Back to reader'
        onClick={onBack}
      >
        <ArrowLeft size={17} /> <span className='max-[380px]:sr-only'>Reader</span>
      </Button>
      <h1 className='shrink-0 text-base font-semibold tracking-tight'>{title}</h1>
      <span className='min-w-0 flex-1 truncate text-xs text-muted-foreground' title={documentName}>
        {documentName}
      </span>
      {children}
    </header>
  );
}
