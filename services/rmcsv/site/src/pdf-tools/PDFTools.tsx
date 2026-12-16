import {
  useEffect,
  useMemo,
  useReducer,
  useRef,
  useState,
  type DragEvent,
  type KeyboardEvent,
  type RefObject,
} from 'react';
import { FilePlus2, Redo2, Undo2 } from 'lucide-react';

import { Button } from '@/components/ui/button';

import { exportMessages, useFileExport } from '../export/useFileExport';
import { prefersFileSharing } from '../library/download';

import { useEditorSources } from './useEditorSources';
import { annotatedDraft, applyPageCommand, cropPages, type PageCommand } from './pageCommands';
import type { Notebook, ToolsSession } from './sources';
import { assemblePDF } from './assemblePDF';
import { EditorPageGrid } from './EditorPageGrid';
import { EditorActions } from './EditorActions';
import {
  editDraft,
  initialDraft,
  groupSources,
  defaultCrop,
  maxPages,
  sides,
  type Page,
  type Selection,
  type Tool,
  type Crop,
} from './editorModel';

import './pdfTools.css';

type Props = {
  session: ToolsSession;
  doc: Notebook;
  current: number;
  initialFiles?: File[];
  startWithCollection?: boolean;
  leaveWarning: RefObject<string>;
};

export default function PDFTools({
  session,
  doc,
  current,
  initialFiles,
  leaveWarning,
  startWithCollection = false,
}: Props) {
  const { exportFile, shareDialog } = useFileExport();
  const [{ pages, selection, undo, redo }, dispatch] = useReducer(
    editDraft,
    { doc, current, empty: startWithCollection },
    initialDraft,
  );
  const nextKey = useRef(doc.pageCount + 1);
  const picked = selection.keys;
  function setSelection(selection: Selection) {
    dispatch({ type: 'select', selection });
  }
  const [tool, setTool] = useState<Tool>('arrange');
  const [crop, setCrop] = useState<Crop>(defaultCrop);
  const [name, setName] = useState(
    (startWithCollection ? 'Collected pages' : doc.name.replace(/\.pdf$/i, '') + ' edited') + '.pdf',
  );
  const [status, setStatus] = useState(''),
    [error, setError] = useState('');
  const [renderWarnings, setRenderWarnings] = useState<string[]>([]);
  const prepared = useRef<{ pages: Page[]; blob: Blob; warnings: string[] } | null>(null);
  useEffect(() => {
    if (prepared.current && prepared.current.pages !== pages) prepared.current = null;
  }, [pages]);
  const [busy, setBusy] = useState(false);
  const [saving, setSaving] = useState(false);
  const [savedPages, setSavedPages] = useState(pages);
  const unsaved = savedPages !== pages;
  useEffect(() => {
    if (!unsaved && !saving) return;
    leaveWarning.current = saving
      ? 'The PDF is still sending. Leave before it finishes?'
      : 'Discard unsaved PDF edits?';
    const warn = (event: BeforeUnloadEvent) => event.preventDefault();
    window.addEventListener('beforeunload', warn);
    return () => {
      leaveWarning.current = '';
      window.removeEventListener('beforeunload', warn);
    };
  }, [leaveWarning, unsaved, saving]);
  const running = useRef<AbortController | null>(null);
  const fileInput = useRef<HTMLInputElement>(null);
  const [drop, setDrop] = useState(false);
  const anchorIndex = useMemo(
    () => pages.findIndex((p) => p.key === selection.anchor),
    [pages, selection.anchor],
  );
  const { sources, previewQueue, pruneSources, addFiles, addCollection } = useEditorSources({
    doc,
    session,
    pageCount: pages.length,
    allocateKey: () => nextKey.current++,
    insert,
    run,
    setStatus,
  });
  const groups = useMemo(() => groupSources(pages, sources), [pages, sources]);
  const validCrop =
    sides.every((side) => Number.isFinite(crop[side]) && crop[side] >= 0) &&
    crop.left + crop.right < 100 &&
    crop.top + crop.bottom < 100;
  const [revealRequest, setRevealRequest] = useState({ key: selection.anchor });
  const reveal = (key: number) => setRevealRequest({ key });
  useEffect(
    () => () => {
      running.current?.abort();
      running.current = null;
    },
    [],
  );

  function replace(next: Page[], select: Selection, message = '') {
    if (next.length > maxPages) {
      setError('A PDF can contain up to 20,000 pages in this library.');
      return false;
    }
    if (next.length === pages.length && next.every((p, i) => p === pages[i])) {
      // Preserve Undo for unchanged margins and same-position moves.
      setSelection(select);
      setError('');
      setStatus('No pages changed.');
      return true;
    }
    setRenderWarnings([]);
    const retained = pruneSources(next, pages);
    dispatch({ type: 'replace', pages: next, selection: select, retained });
    setStatus(message);
    setError('');
    return true;
  }
  function insert(add: Page[]) {
    const at = anchorIndex < 0 ? pages.length : anchorIndex + 1;
    const anchor = add.at(-1)!.key;
    if (
      replace([...pages.slice(0, at), ...add, ...pages.slice(at)], {
        keys: new Set(add.map((p) => p.key)),
        anchor,
      })
    ) {
      reveal(add[0].key);
      return true;
    }
    return false;
  }
  function run(action: (signal: AbortSignal) => Promise<void>) {
    if (running.current) return;
    const controller = new AbortController();
    const signal = AbortSignal.any([controller.signal, session.signal]);
    running.current = controller;
    setBusy(true);
    setError('');
    setStatus('');
    void action(signal)
      .catch((e) => {
        if (controller.signal.aborted) return;
        setStatus('');
        setError(e instanceof Error ? e.message : 'Could not finish this operation.');
      })
      .finally(() => {
        if (!controller.signal.aborted) {
          setBusy(false);
          setSaving(false);
        }
        if (running.current === controller) running.current = null;
      });
  }
  useEffect(() => {
    if (startWithCollection) addCollection();
    else if (initialFiles?.length) addFiles(initialFiles);
    // Entry actions belong to the draft opened from the reader.
  }, []);

  function selectAnnotated(before: boolean, after: boolean) {
    run(async (signal) => {
      const { keys, anchor } = await annotatedDraft(pages, groups, before, after, signal, setStatus);
      setSelection({ keys, anchor });
      reveal(anchor);
      setTool('arrange');
      setStatus(keys.size ? 'Annotated selection ready.' : 'No annotated pages found.');
    });
  }

  function exportPDF(save: boolean) {
    const filename =
      name
        .trim()
        .replace(/\.pdf$/i, '')
        .trim() + '.pdf';
    if (filename === '.pdf') {
      setError('Enter a file name.');
      return;
    }
    if (tool === 'crop' && picked.size && !validCrop) {
      setError('The margins must leave part of the page visible.');
      return;
    }
    // Exporting directly from the crop preview uses the visible margins.
    const output = tool === 'crop' && picked.size ? cropPages(pages, picked, crop) : pages;
    if (output !== pages) replace(output, selection);
    if (tool === 'crop') setTool('arrange');
    run(async (signal) => {
      await session.requireCurrent();
      signal.throwIfAborted();
      let result = prepared.current;
      if (result?.pages !== output) {
        result = await assemblePDF(output, groups, session.library, setStatus, signal);
        if (result.blob.size <= 64 * 1024 * 1024) prepared.current = result;
      }
      const { blob, warnings } = result;
      setRenderWarnings(warnings);
      if (save) {
        await session.requireCurrent();
        signal.throwIfAborted();
        setSaving(true);
        setStatus('Sending encrypted PDF…');
        await session.upload(
          new File([blob], filename, { type: 'application/pdf' }),
          doc.entry.parent,
          signal,
        );
        signal.throwIfAborted();
        setSavedPages(output);
        setStatus('PDF sent for sync.');
      } else {
        const outcome = await exportFile(blob, filename, signal, session.requireCurrent);
        signal.throwIfAborted();
        if (outcome !== 'cancelled') setSavedPages(output);
        setStatus(exportMessages[outcome]);
      }
    });
  }
  function dragFiles(e: DragEvent) {
    return e.dataTransfer.types.includes('Files');
  }
  function applyEdit(command: PageCommand) {
    try {
      const next = applyPageCommand(pages, selection, command, () => nextKey.current++);
      if (!replace(next.pages, next.selection)) return;
      if (next.reveal !== undefined) reveal(next.reveal);
      setTool('arrange');
    } catch (error) {
      setError(error instanceof Error ? error.message : 'Could not edit the selected pages.');
    }
  }
  function stepHistory(direction: 'undo' | 'redo') {
    const next = direction === 'undo' ? undo[0] : redo[0];
    if (!next || busy) return;
    dispatch({ type: direction });
    reveal(next.selection.anchor);
    setTool('arrange');
    setRenderWarnings([]);
    setError('');
    setStatus('');
  }

  function selectAll(all: boolean) {
    setSelection({ keys: all ? new Set(pages.map((p) => p.key)) : new Set(), anchor: selection.anchor });
  }

  function keyboard(event: KeyboardEvent<HTMLDivElement>) {
    const target = event.target;
    if (
      busy ||
      event.defaultPrevented ||
      event.altKey ||
      event.nativeEvent.isComposing ||
      !(target instanceof Element) ||
      !event.currentTarget.contains(target) ||
      target.closest('input, select, textarea')
    )
      return;
    if (event.ctrlKey || event.metaKey) {
      const key = event.key.toLowerCase();
      if (key === 'z' || (key === 'y' && event.ctrlKey && !event.shiftKey)) {
        event.preventDefault();
        if (!event.repeat) stepHistory(key === 'y' || event.shiftKey ? 'redo' : 'undo');
      } else if (key === 'a' && !event.shiftKey && target.closest('.pdf-page-scroll')) {
        event.preventDefault();
        selectAll(true);
      }
    } else if (event.key === 'Escape' && !event.shiftKey && tool !== 'arrange') {
      event.preventDefault();
      pickTool('arrange');
    }
  }

  function pickTool(tool: Tool) {
    setTool(tool);
    setError('');
    setStatus('');
    if (tool === 'crop')
      setCrop(
        pages.find((p) => p.key === selection.anchor && picked.has(p.key))?.crop ??
          pages.find((p) => picked.has(p.key))?.crop ??
          defaultCrop,
      );
  }
  return (
    <div
      className='pdf-tools'
      onKeyDown={keyboard}
      data-pdf-drop=''
      data-dragging={drop || undefined}
      onDragEnter={(e) => {
        if (dragFiles(e)) {
          e.preventDefault();
          setDrop(true);
        }
      }}
      onDragOver={(e) => {
        if (dragFiles(e)) {
          e.preventDefault();
          e.dataTransfer.dropEffect = busy ? 'none' : 'copy';
        }
      }}
      onDragLeave={(e) => {
        if (!(e.relatedTarget instanceof Node) || !e.currentTarget.contains(e.relatedTarget)) setDrop(false);
      }}
      onDrop={(e) => {
        if (dragFiles(e)) {
          e.preventDefault();
          e.stopPropagation();
          setDrop(false);
          addFiles(Array.from(e.dataTransfer.files));
        }
      }}
    >
      <fieldset className='pdf-toolbar' disabled={busy}>
        <legend className='sr-only'>Page tools</legend>
        <input
          type='file'
          accept='.pdf,application/pdf'
          multiple
          ref={fileInput}
          hidden
          onChange={(e) => {
            addFiles(Array.from(e.target.files ?? []));
            e.target.value = '';
          }}
        />
        <Button
          variant='outline'
          onClick={() => fileInput.current?.click()}
          title={anchorIndex < 0 ? 'Append PDFs' : 'Insert PDFs after page ' + (anchorIndex + 1)}
        >
          <FilePlus2 aria-hidden='true' /> Add PDF
        </Button>
        <Button variant='outline' onClick={addCollection}>
          Add collected
        </Button>
        <select aria-label='Page tool' value={tool} onChange={(e) => pickTool(e.target.value as Tool)}>
          <option value='arrange'>Arrange pages</option>
          <option value='crop'>Crop margins</option>
          <option value='notes'>Insert note pages</option>
          <option value='split'>Split spreads</option>
          <option value='interleave'>Interleave scans</option>
          <option value='annotated'>Select annotated</option>
        </select>
        <Button
          variant='ghost'
          size='icon'
          className='ms-auto'
          aria-label='Undo last edit'
          title='Undo last edit'
          disabled={!undo.length}
          onClick={() => stepHistory('undo')}
        >
          <Undo2 aria-hidden='true' />
        </Button>
        <Button
          variant='ghost'
          size='icon'
          aria-label='Redo edit'
          title='Redo edit'
          disabled={!redo.length}
          onClick={() => stepHistory('redo')}
        >
          <Redo2 aria-hidden='true' />
        </Button>
      </fieldset>
      <EditorActions
        count={pages.length}
        selectedCount={picked.size}
        busy={busy}
        tool={tool}
        crop={crop}
        setCrop={setCrop}
        validCrop={validCrop}
        groups={groups}
        onEdit={applyEdit}
        onSelectAll={selectAll}
        selectAnnotated={selectAnnotated}
      />
      <EditorPageGrid
        pages={pages}
        sources={sources}
        picked={picked}
        busy={busy}
        draftCrop={tool === 'crop' && validCrop ? crop : undefined}
        previewQueue={previewQueue}
        revealRequest={revealRequest}
        reveal={reveal}
        anchorIndex={anchorIndex}
        onSelect={(next) => {
          setSelection(next);
          setStatus('');
          setError('');
        }}
        onReorder={replace}
      />
      <footer className='rd-export-footer'>
        <output className='rd-export-status' aria-live='polite'>
          <span>
            {pages.length} {pages.length === 1 ? 'page' : 'pages'}
          </span>
          {status && <span>{status}</span>}
          {renderWarnings.length > 0 && <span>{renderWarnings.join(' ')}</span>}
          {error && (
            <span role='alert' className='rd-error'>
              {error}
            </span>
          )}
          {busy && !saving && (
            <Button
              variant='outline'
              type='button'
              onClick={() => {
                running.current?.abort();
                running.current = null;
                setBusy(false);
                setStatus('Canceled.');
              }}
            >
              Cancel
            </Button>
          )}
        </output>
        <div className='pdf-output'>
          <input
            type='text'
            aria-label='Output file name'
            value={name}
            disabled={busy}
            onChange={(e) => setName(e.target.value)}
          />
          <Button
            variant='outline'
            type='button'
            disabled={busy || !pages.length || !name.trim()}
            onClick={() => exportPDF(true)}
          >
            Save to Library
          </Button>
          <Button
            type='button'
            disabled={busy || !pages.length || !name.trim()}
            onClick={() => exportPDF(false)}
          >
            {prefersFileSharing() ? 'Export PDF' : 'Download PDF'}
          </Button>
        </div>
      </footer>
      {shareDialog}
    </div>
  );
}
