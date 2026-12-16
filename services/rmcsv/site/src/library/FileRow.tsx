import { memo, useRef } from 'react';

import { TableRow, TableCell } from '@/components/ui/table';
import { Button } from '@/components/ui/button';
import {
  DropdownMenu,
  DropdownMenuTrigger,
  DropdownMenuContent,
  DropdownMenuItem,
} from '@/components/ui/dropdown-menu';

import { Icon } from '../components/Icon';

import type { Edit } from './ChangeDialog';
import type { Download, LibraryDocument, LibraryChange } from './types';
import { documentKinds } from './documentKinds';
import { prefersFileSharing } from './download';

const dateFormat = new Intl.DateTimeFormat(undefined, { month: 'short', day: 'numeric', year: 'numeric' });
export type RowActions = {
  onEdit: (edit: Edit) => void;
  onChange: (change: LibraryChange) => void;
  onExport: (doc: LibraryDocument) => void;
};
export const FileRow = memo(function FileRow({
  doc,
  busy,
  location,
  dropTarget,
  download,
  onEdit,
  onChange,
  onExport,
}: RowActions & {
  doc: LibraryDocument;
  busy: boolean;
  location: 'hidden' | 'plain' | 'link';
  dropTarget: boolean;
  download: Download;
}) {
  const trigger = useRef<HTMLButtonElement>(null);
  const pendingEdit = useRef<Edit | null>(null);
  function selectEdit(edit: Edit) {
    pendingEdit.current = edit;
  }
  const [type, icon] = documentKinds[doc.kind];
  const folder = doc.kind === 'folder';
  const path =
    location !== 'hidden' && [doc.trash ? 'Trash' : 'Library', doc.folder].filter(Boolean).join(' / ');
  const href = folder ? '#' + (doc.trash ? 'trash' : 'files') + '/' + doc.id : '#doc/' + doc.id;
  return (
    <TableRow
      data-upload-folder={folder && !doc.trash ? doc.id : undefined}
      className={dropTarget ? 'bg-accent outline-2 -outline-offset-2 outline-primary' : undefined}
    >
      <TableCell className='relative' aria-labelledby={'name-' + doc.id}>
        <div className='flex min-w-0 items-center gap-2'>
          <span className='flex shrink-0 text-muted-foreground' title={type}>
            <Icon name={icon} size={17} />
            <span className='sr-only'>{type}</span>
          </span>
          <div className='min-w-0 [&_small]:block [&_small]:truncate [&_small]:text-[.67rem] [&_small]:text-muted-foreground'>
            <div className='flex min-w-0 items-center gap-1.5'>
              <a
                className='truncate after:absolute after:inset-0 hover:text-primary hover:underline'
                id={'name-' + doc.id}
                href={href}
                title={doc.title}
              >
                {doc.title}
              </a>
              {doc.pinned && (
                <span className='shrink-0 text-primary'>
                  <Icon name='star' size={12} />
                  <span className='sr-only'>Favorite</span>
                </span>
              )}
            </div>
            {path && (
              <small>
                {location === 'link' ? (
                  <a
                    className='relative hover:text-primary hover:underline'
                    href={doc.folder ? '#files/' + doc.parent : '#files'}
                    title={'Open ' + path}
                  >
                    {path}
                  </a>
                ) : (
                  path
                )}
              </small>
            )}
          </div>
        </div>
      </TableCell>
      <TableCell className='w-[7.3rem] max-[380px]:w-[5.7rem] text-xs text-muted-foreground sm:w-44'>
        {doc.modified ? dateFormat.format(doc.modified) : 'Unknown'}
      </TableCell>
      <TableCell aria-label={'Actions for ' + doc.title} className='w-14 max-[380px]:w-12 sm:w-[4.4rem]'>
        <DropdownMenu modal={false}>
          <DropdownMenuTrigger asChild>
            <Button ref={trigger} variant='ghost' size='icon' aria-label={'Actions for ' + doc.title}>
              <Icon name='ellipsis' size={17} />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent
            align='end'
            onCloseAutoFocus={(event) => {
              if (!pendingEdit.current) return;
              event.preventDefault();
              trigger.current?.focus({ preventScroll: true });
              onEdit(pendingEdit.current);
              pendingEdit.current = null;
            }}
          >
            {!folder && <DropdownMenuItem onSelect={() => onExport(doc)}>Export…</DropdownMenuItem>}
            {!folder && (
              <DropdownMenuItem disabled={busy} onSelect={() => download(doc, 'rmdoc')}>
                {prefersFileSharing() ? 'Export .rmdoc' : 'Download .rmdoc'}
              </DropdownMenuItem>
            )}
            {doc.kind === 'pdf' && (
              <DropdownMenuItem disabled={busy} onSelect={() => download(doc, 'pdf')}>
                Original PDF
              </DropdownMenuItem>
            )}
            {doc.kind === 'epub' && (
              <DropdownMenuItem disabled={busy} onSelect={() => download(doc, 'epub')}>
                Original EPUB
              </DropdownMenuItem>
            )}
            {doc.inheritedTrash ? (
              <DropdownMenuItem disabled>Restore the enclosing folder first</DropdownMenuItem>
            ) : doc.trash ? (
              <DropdownMenuItem disabled={busy} onSelect={() => selectEdit({ action: 'restore', doc })}>
                Restore…
              </DropdownMenuItem>
            ) : (
              <>
                <DropdownMenuItem
                  disabled={busy}
                  onSelect={() => onChange({ action: 'favorite', document: doc.id, favorite: !doc.pinned })}
                >
                  {doc.pinned ? 'Remove from Favorites' : 'Add to Favorites'}
                </DropdownMenuItem>
                <DropdownMenuItem disabled={busy} onSelect={() => selectEdit({ action: 'rename', doc })}>
                  Rename…
                </DropdownMenuItem>
                <DropdownMenuItem disabled={busy} onSelect={() => selectEdit({ action: 'move', doc })}>
                  Move…
                </DropdownMenuItem>
                <DropdownMenuItem disabled={busy} onSelect={() => selectEdit({ action: 'trash', doc })}>
                  Move to Trash…
                </DropdownMenuItem>
              </>
            )}
          </DropdownMenuContent>
        </DropdownMenu>
      </TableCell>
    </TableRow>
  );
});
