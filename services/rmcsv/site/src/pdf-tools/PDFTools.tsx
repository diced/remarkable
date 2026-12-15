import { useEffect, useMemo, useReducer, useRef, useState, type DragEvent } from 'react';
import { FilePlus2, Undo2 } from 'lucide-react';

import { Button } from '@/components/ui/button';

import { exportMessages, useFileExport } from '../export/useFileExport';
import { prefersFileSharing } from '../library/download';

import { useEditorSources } from './useEditorSources';
import { applyPageCommand, type PageCommand } from './pageCommands';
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
};

export default function PDFTools({
  session,
  doc,
  current,
  initialFiles,
  startWithCollection = false,
}: Props) {
  const [first] = useState(doc);
  const { exportFile, shareDialog } = useFileExport();
  const [{ pages, selection, undo: last }, dispatch] = useReducer(
    editDraft,
    { doc: first, current, empty: startWithCollection },
    initialDraft,
  );
  const nextKey = useRef(first.pageCount + 1);
  const picked = selection.keys;
  function setSelection(selection: Selection) {
    dispatch({ type: 'select', selection });
  }
  const [tool, setTool] = useState<Tool>('arrange');
  const [crop, setCrop] = useState<Crop>(defaultCrop);
  const [name, setName] = useState(
    (startWithCollection ? 'Collected pages' : first.name.replace(/\.pdf$/i, '') + ' edited') + '.pdf',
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
  const running = useRef<AbortController | null>(null);
  const fileInput = useRef<HTMLInputElement>(null);
  const [drop, setDrop] = useState(false);
  const anchorIndex = useMemo(
    () => pages.findIndex((p) => p.key === selection.anchor),
    [pages, selection.anchor],
  );
  // A draft can contain sheets collected from one notebook across several syncs.
  const { sources, previewQueue, pruneSources, addFiles, addCollection } = useEditorSources({
    doc: first,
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
    setRenderWarnings([]);
    pruneSources(next, pages);
    dispatch({ type: 'replace', pages: next, selection: select });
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

  function choose(page: Page, extend = false) {
    const keys = new Set(picked);
    const include = !keys.has(page.key);
    const toggle = (key: number) => {
      if (include) keys.add(key);
      else keys.delete(key);
    };
    if (extend && anchorIndex !== -1) {
      const to = pages.indexOf(page);
      for (let i = Math.min(anchorIndex, to); i <= Math.max(anchorIndex, to); i++) toggle(pages[i].key);
    } else toggle(page.key);
    setSelection({ keys, anchor: page.key });
    setStatus('');
    setError('');
  }
  function selectAnnotated(before: boolean, after: boolean) {
    run(async (signal) => {
      const keys = new Set<number>();
      for (const group of groups) {
        if (!('doc' in group.source)) continue;
        const book = group.source.doc;
        const marked: boolean[] = [];
        setStatus('Finding annotations in ' + book.name);
        for (let i = 0; i < book.pageCount; i++) {
          signal.throwIfAborted();
          marked[i] = book.pages[i].annotated && (await book.annotated(i, signal));
        }
        for (const p of group.pages) {
          const i = p.page - 1;
          if (!p.note && (marked[i] || (before && marked[i + 1]) || (after && marked[i - 1])))
            keys.add(p.key);
        }
      }
      signal.throwIfAborted();
      const anchor = keys.values().next().value ?? 0;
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
    const output =
      tool === 'crop' && picked.size
        ? pages.map((p) => (picked.has(p.key) ? { ...p, crop: { ...crop } } : p))
        : pages;
    if (output !== pages) {
      replace(output, selection);
      setTool('arrange');
    }
    run(async (signal) => {
      await session.requireCurrent();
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
        setStatus('PDF sent for sync.');
      } else {
        const outcome = await exportFile(blob, filename, signal, session.requireCurrent);
        signal.throwIfAborted();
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
          disabled={!last}
          onClick={() => {
            const previous = last!;
            pruneSources(previous.pages, []);
            dispatch({ type: 'undo' });
            reveal(previous.selection.anchor);
            setError('');
            setStatus('');
          }}
        >
          <Undo2 aria-hidden='true' />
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
        onSelectAll={(all) =>
          setSelection({ keys: all ? new Set(pages.map((p) => p.key)) : new Set(), anchor: selection.anchor })
        }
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
        choose={choose}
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
