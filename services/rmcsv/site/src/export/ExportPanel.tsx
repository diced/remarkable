import { useEffect, useRef, useState, useCallback } from 'react';
import { FileArchive } from 'lucide-react';

import { DocumentPanelHeader } from '@/components/DocumentPanelHeader';
import { Button } from '@/components/ui/button';

import type { Library } from '../library/types';
import { prefersFileSharing } from '../library/download';

import type { ExportFormat } from './documentExport';
import { PageSelection } from './selection';
import { formats, updateURL, type Revision } from './exportOptions';
import { useDocumentExport } from './useDocumentExport';
import ExportPicker, { type PickerPosition } from './ExportPicker';

import './export.css';

type Props = {
  library: Library;
  documentID: string;
  currentPage: number;
  sessionSignal: AbortSignal;
  requireCurrent: () => Promise<void>;
  onClose: () => void;
  onTools?: () => void;
};
export function ExportPanel(props: Props) {
  const revision = useRef<Revision | undefined>(undefined);
  const remember = useCallback((next: Revision) => {
    const previous = revision.current;
    revision.current = next;
    return previous;
  }, []);
  const [retry, setRetry] = useState(0);
  return (
    <DocumentExport
      key={[props.documentID, props.library.head.signature, props.currentPage, retry].join('/')}
      {...props}
      remember={remember}
      onRetry={() => setRetry((x) => x + 1)}
    />
  );
}

function DocumentExport({
  remember,
  onRetry,
  library,
  documentID,
  currentPage,
  sessionSignal,
  requireCurrent,
  onClose,
  onTools,
}: Props & { remember: (value: Revision) => Revision | undefined; onRetry: () => void }) {
  const backButton = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    backButton.current?.focus({ preventScroll: true });
  }, []);
  const {
    doc,
    source,
    options,
    current,
    change,
    count,
    whole,
    scan,
    verified,
    selection,
    loading,
    loadError,
    notice,
    busy,
    exported,
    shareDialog,
    start,
    cancel,
    available,
  } = useDocumentExport({ library, documentID, currentPage, sessionSignal, requireCurrent, remember });
  const action = prefersFileSharing() ? 'Export' : 'Download';
  const pickerPosition = useRef<PickerPosition | null>(null);
  const restorePosition = useCallback(() => pickerPosition.current, []);
  const savePosition = useCallback((pos: PickerPosition) => {
    pickerPosition.current = pos;
  }, []);
  return (
    <section className='rd-export' aria-label='Export document'>
      <DocumentPanelHeader title='Export' documentName={doc?.title} onBack={onClose} backRef={backButton}>
        {onTools && (
          <Button
            variant='outline'
            type='button'
            disabled={busy}
            onClick={() => {
              if (source) updateURL(options, source.revision, current, documentID);
              onTools();
            }}
          >
            PDF tools
          </Button>
        )}
      </DocumentPanelHeader>
      <form
        className='rd-export-form'
        onSubmit={(e) => {
          e.preventDefault();
          void start();
        }}
      >
        {!whole && source && count > 0 ? (
          <fieldset className='rd-picker' disabled={busy}>
            <legend className='sr-only'>Pages</legend>
            <div className='rd-picker-tools'>
              <div className='rd-options'>
                {(['all', 'current', 'range', 'annotated'] as const).map((mode) => (
                  <label key={mode}>
                    <input
                      type='radio'
                      name='rd-page-choice'
                      checked={options.mode === mode}
                      onChange={() => change({ mode, text: selection?.toText() ?? '' })}
                    />
                    {
                      {
                        all: 'All pages',
                        current: 'Current page',
                        range: 'Page range',
                        annotated: 'Annotated pages',
                      }[mode]
                    }
                  </label>
                ))}
              </div>
              {options.mode === 'annotated' && count > 1 && (
                <div className='rd-options'>
                  {(['before', 'after'] as const).map((k) => (
                    <label key={k}>
                      <input
                        type='checkbox'
                        checked={options[k]}
                        onChange={(e) => change({ [k]: e.target.checked })}
                      />
                      Page {k}
                    </label>
                  ))}
                </div>
              )}
              {options.mode === 'range' && (
                <label className='rd-range'>
                  <span className='sr-only'>Pages to export</span>
                  <input
                    value={options.text}
                    maxLength={120000}
                    placeholder='1, 3-7, 9'
                    aria-invalid={!!options.text && !selection}
                    onChange={(e) => change({ text: e.target.value })}
                  />
                </label>
              )}
              <Button
                variant='ghost'
                size='sm'
                className='rd-picker-clear'
                type='button'
                disabled={!selection?.size}
                aria-label='Clear selection'
                onClick={() => change({ mode: options.mode === 'range' ? 'range' : 'picked', text: '' })}
              >
                Clear
              </Button>
            </div>
            <ExportPicker
              book={source.book}
              current={current}
              restore={restorePosition}
              save={savePosition}
              selected={selection}
              onSelect={(n, anchor) =>
                change({
                  mode: 'picked',
                  text: (selection ?? PageSelection.empty).toggle(n, anchor).toText(),
                })
              }
            />
          </fieldset>
        ) : (
          <div className='rd-export-source'>
            {whole ? (
              <>
                <FileArchive />
                <p>{formats[options.format]}</p>
              </>
            ) : loading ? (
              <output>Opening document…</output>
            ) : loadError ? (
              <>
                <p role='alert'>{loadError}</p>
                <Button variant='outline' type='button' onClick={onRetry}>
                  Retry
                </Button>
              </>
            ) : (
              <p>No pages to export.</p>
            )}
          </div>
        )}
        <footer className='rd-export-footer'>
          <div className='rd-export-status'>
            {!whole && (
              <output>
                {scan && !verified
                  ? 'Finding annotated pages…'
                  : scan && verified?.error
                    ? verified.error
                    : options.review
                      ? 'The page order changed. Review your selection.'
                      : options.mode === 'range' && options.text && !selection
                        ? 'Use page numbers from 1 to ' + count
                        : (selection?.size ?? 0) + ' selected'}
              </output>
            )}
            {!whole && options.review && !!selection?.size && (
              <Button variant='outline' type='button' onClick={() => change({})}>
                Use remaining pages
              </Button>
            )}
            <output aria-live='polite'>{notice}</output>
          </div>
          <div className='rd-export-submit'>
            <label className='rd-format'>
              <span className='sr-only'>File format</span>
              <select
                value={options.format}
                disabled={busy || loading}
                onChange={(e) => change({ format: e.target.value as ExportFormat })}
              >
                {Object.entries(formats)
                  .filter(([key]) =>
                    key === 'epub'
                      ? available.includes(documentID + '.epub')
                      : key === 'original-pdf'
                        ? available.includes(documentID + '.pdf')
                        : true,
                  )
                  .map(([key, label]) => (
                    <option key={key} value={key}>
                      {label}
                    </option>
                  ))}
              </select>
            </label>
            <Button
              type='submit'
              disabled={!doc || busy || (!whole && (!source || !selection?.size || options.review))}
            >
              {busy ? 'Preparing' : exported ? action + ' again' : action}
            </Button>
            {busy && (
              <Button variant='outline' type='button' onClick={cancel}>
                Cancel
              </Button>
            )}
          </div>
        </footer>
      </form>
      {shareDialog}
    </section>
  );
}
