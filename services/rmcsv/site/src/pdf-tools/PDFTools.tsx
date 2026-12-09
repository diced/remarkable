import {
  memo,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
  type DragEvent,
  type KeyboardEvent,
} from 'react';
import { Check, FilePlus2, GripVertical, Undo2 } from 'lucide-react';
import type { Notebook, ToolsSession } from './sources';
import { readCollection, resolveCollectedPage } from './pageCollection';
import { exportDocument } from '../export/documentExport';
import LocalPDFPreview, { LocalPreviews } from './LocalPDFPreview';
import { buildPDF, openLocalPDF, type LocalPDF, type OutputPage } from './pdfToolsEngine';
import { pageGridInset, pageRowHeight as rowHeight, usePageDrag } from './usePageDrag';
import './pdfTools.css';

type Source = { name: string } & ({ doc: Notebook } | { file: File; pdf: LocalPDF });
type Page = OutputPage & { key: number; split?: 'left' | 'right'; bounds?: Crop };
type SourceGroup = { id: string; source: Source; keys: string[]; pages: Page[] };
type Crop = NonNullable<OutputPage['crop']>;
type Tool = 'arrange' | 'crop' | 'notes' | 'split' | 'interleave' | 'annotated';
type Selection = { keys: Set<number>; anchor: number };
const maxPages = 20_000;
const cleanCrop: Crop = { top: 0, right: 0, bottom: 0, left: 0 };
const defaultCrop: Crop = { top: 5, right: 5, bottom: 5, left: 5 };
const sides = ['top', 'right', 'bottom', 'left'] as const;
const nothingSelected: Selection = { keys: new Set(), anchor: 0 };
const remoteKey = (doc: Notebook) => 'document/' + doc.id + '/' + doc.version;
const Preview = memo(function Preview({
  source,
  page,
  draft,
  queue,
}: {
  source: Source;
  page: Page;
  draft?: Crop;
  queue: LocalPreviews;
}) {
  const host = useRef<HTMLSpanElement>(null);
  const [aspect, setAspect] = useState(0.75);
  useLayoutEffect(() => {
    const el = host.current!;
    function measure() {
      const image = el.querySelector('img');
      if (image?.naturalWidth && image.naturalHeight) setAspect(image.naturalWidth / image.naturalHeight);
    }
    // A cached tablet thumbnail can be reattached after its load event.
    const observer = new MutationObserver(measure);
    observer.observe(el, { childList: true, subtree: true });
    el.addEventListener('load', measure, true);
    measure();
    return () => {
      observer.disconnect();
      el.removeEventListener('load', measure, true);
    };
  }, []);
  const crop = fullCrop(page, draft ?? page.crop);
  const x = crop.left / 100,
    y = crop.top / 100;
  const w = 1 - (crop.left + crop.right) / 100,
    h = 1 - (crop.top + crop.bottom) / 100;
  const imageStyle: CSSProperties = {
    width: 100 / w + '%',
    height: 100 / h + '%',
    left: (-100 * x) / w + '%',
    top: (-100 * y) / h + '%',
  };
  return (
    <span className='pdf-preview' ref={host} aria-hidden='true'>
      <span
        className='pdf-preview-clip'
        style={{ aspectRatio: (aspect * w) / h, width: `min(100cqw, ${((aspect * w) / h) * 100}cqh)` }}
      >
        <span className='pdf-preview-image' style={imageStyle} data-measure-only={page.note ? '' : undefined}>
          <LocalPDFPreview
            pdf={'doc' in source ? source.doc.preview : source.pdf}
            source={page.source}
            number={page.page}
            queue={queue}
          />
        </span>
        {page.note && <span className={'pdf-note ' + page.note} />}
      </span>
    </span>
  );
});

// Keep the bounds of a split separate so later margin edits stay inside that half.
function fullCrop(page: Page, crop = cleanCrop): Crop {
  const bounds = page.bounds ?? cleanCrop;
  const width = 1 - (bounds.left + bounds.right) / 100;
  const height = 1 - (bounds.top + bounds.bottom) / 100;
  return {
    top: bounds.top + height * crop.top,
    bottom: bounds.bottom + height * crop.bottom,
    left: bounds.left + width * crop.left,
    right: bounds.right + width * crop.right,
  };
}

function pageLabel(page: Page, source: Source) {
  if (page.note) return page.note === 'lined' ? 'Lined note' : 'Blank note';
  const half = page.split ? ' (' + page.split + ')' : '';
  return source.name + ', page ' + page.page + half;
}

function arrange(pages: Page[], keys: Set<number>, start: number) {
  const moved = pages.filter((p) => keys.has(p.key));
  const rest = pages.filter((p) => !keys.has(p.key));
  const at = Math.max(0, Math.min(start, rest.length));
  return [...rest.slice(0, at), ...moved, ...rest.slice(at)];
}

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
  const firstKey = remoteKey(first);
  const [sources, setSources] = useState(
    () => new Map<string, Source>([[firstKey, { name: first.name, doc: first }]]),
  );
  const [pages, setPages] = useState<Page[]>(() =>
    startWithCollection
      ? []
      : Array.from({ length: first.pageCount }, (_, i) => ({ source: firstKey, page: i + 1, key: i + 1 })),
  );
  const nextKey = useRef(first.pageCount + 1);
  const startPage = pages[Math.max(0, Math.min(current - 1, pages.length - 1))];
  const [selection, setSelection] = useState<Selection>(() =>
    startPage ? { keys: new Set([startPage.key]), anchor: startPage.key } : nothingSelected,
  );
  const picked = selection.keys;
  const [last, setLast] = useState<{ pages: Page[]; selection: Selection } | null>(null);
  const [tool, setTool] = useState<Tool>('arrange');
  const [crop, setCrop] = useState<Crop>(defaultCrop);
  const [note, setNote] = useState<'blank' | 'lined'>('lined');
  const [reverse, setReverse] = useState(false);
  const [front, setFront] = useState('');
  const [back, setBack] = useState('');
  const [before, setBefore] = useState(false),
    [after, setAfter] = useState(false);
  const [position, setPosition] = useState('');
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
  const [previewQueue] = useState(() => new LocalPreviews());
  const locals = useRef(new Set<LocalPDF>());
  const fileInput = useRef<HTMLInputElement>(null);
  const scroller = useRef<HTMLDivElement>(null);
  const [drop, setDrop] = useState(false);
  const [viewport, setViewport] = useState({ width: 0, height: 0, top: 0 });
  const cols = Math.max(1, Math.floor((viewport.width - 2 * pageGridInset) / 148));
  const firstRow = Math.max(0, Math.floor(viewport.top / rowHeight) - 1);
  const endRow = Math.ceil((viewport.top + viewport.height) / rowHeight) + 1;
  const firstIndex = Math.min(firstRow, Math.max(0, Math.ceil(pages.length / cols) - 1)) * cols;
  const slice =
    viewport.width && viewport.height
      ? pages.slice(firstIndex, Math.max(firstIndex + cols, endRow * cols))
      : [];
  const anchorIndex = useMemo(
    () => pages.findIndex((p) => p.key === selection.anchor),
    [pages, selection.anchor],
  );
  // A draft can contain sheets collected from one notebook across several syncs.
  const { groups, byVersion } = useMemo(() => {
    const groups = new Map<string, SourceGroup>(),
      byVersion = new Map<string, SourceGroup>();
    for (const page of pages) {
      let group = byVersion.get(page.source);
      if (!group) {
        const source = sources.get(page.source)!;
        const id = 'doc' in source ? 'document/' + source.doc.id : page.source;
        group = groups.get(id) ?? { id, source, keys: [], pages: [] };
        groups.set(id, group);
        byVersion.set(page.source, group);
        group.keys.push(page.source);
      }
      group.pages.push(page);
    }
    return { groups: [...groups.values()], byVersion };
  }, [pages, sources]);
  const fronts = groups.find((g) => g.id === front) ?? groups[0];
  const backs = groups.find((g) => g.id === back && g !== fronts) ?? groups.find((g) => g !== fronts);
  const validCrop =
    sides.every((side) => Number.isFinite(crop[side]) && crop[side] >= 0) &&
    crop.left + crop.right < 100 &&
    crop.top + crop.bottom < 100;
  const [revealRequest, setRevealRequest] = useState({ key: startPage?.key ?? 0 });
  const revealed = useRef<typeof revealRequest | null>(null);
  const reveal = (key: number) => setRevealRequest({ key });
  const [focusedKey, setFocusedKey] = useState(startPage?.key ?? 0);
  const pendingFocus = useRef(0);
  const focusKey = slice.some((p) => p.key === focusedKey)
    ? focusedKey
    : pages[Math.min(pages.length - 1, Math.floor(viewport.top / rowHeight) * cols)]?.key;

  useLayoutEffect(() => {
    const el = scroller.current!;
    const measure = () =>
      setViewport((v) =>
        v.width === el.clientWidth && v.height === el.clientHeight && v.top === el.scrollTop
          ? v
          : { width: el.clientWidth, height: el.clientHeight, top: el.scrollTop },
      );
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    const scroll = measure;
    el.addEventListener('scroll', scroll, { passive: true });
    measure();
    return () => {
      observer.disconnect();
      el.removeEventListener('scroll', scroll);
    };
  }, [session]);
  useLayoutEffect(() => {
    if (revealed.current === revealRequest || !viewport.width || !viewport.height) return;
    revealed.current = revealRequest;
    const n = pages.findIndex((p) => p.key === revealRequest.key);
    if (n !== -1) {
      const top = Math.floor(n / cols) * rowHeight;
      const el = scroller.current!;
      if (top < el.scrollTop) el.scrollTop = top;
      else if (top + rowHeight > el.scrollTop + el.clientHeight)
        el.scrollTop = Math.max(0, top + rowHeight - el.clientHeight);
    }
  }, [cols, pages, revealRequest, viewport.width, viewport.height]);
  useLayoutEffect(() => {
    if (!pendingFocus.current) return;
    const button = scroller.current?.querySelector<HTMLButtonElement>(
      '[data-output-key="' + pendingFocus.current + '"]',
    );
    if (button) {
      pendingFocus.current = 0;
      button.focus({ preventScroll: true });
    }
  });
  useEffect(
    () => () => {
      running.current?.abort();
      running.current = null;
      previewQueue.clear();
      for (const pdf of locals.current) pdf.dispose();
      locals.current.clear();
    },
    [previewQueue],
  );

  function pruneSources(nextPages: Page[], undoPages: Page[]) {
    const keep = new Set([...nextPages, ...undoPages].map((p) => p.source));
    const next = new Map(sources);
    for (const [id, source] of sources) {
      if (keep.has(id)) continue;
      next.delete(id);
      if ('pdf' in source) {
        previewQueue.forgetSource(id);
        source.pdf.dispose();
        locals.current.delete(source.pdf);
      } else if (source.doc !== doc) {
        previewQueue.forgetSource(id);
        session.release(source.doc.id);
      }
    }
    if (next.size !== sources.size) setSources(next);
  }
  function replace(next: Page[], select: Selection, message = '') {
    if (next.length > maxPages) {
      setError('A PDF can contain up to 20,000 pages in this library.');
      return false;
    }
    setRenderWarnings([]);
    pruneSources(next, pages);
    setLast({ pages, selection });
    setPages(next);
    setSelection(select);
    setStatus(message);
    setError('');
    return true;
  }
  const marker = useRef<HTMLDivElement>(null);
  const moving = usePageDrag({
    marker,
    scroller,
    pages,
    selected: picked,
    columns: cols,
    busy,
    onDrop(key, keys, boundary) {
      let position = 0;
      for (let i = 0; i < boundary; i++) if (!keys.has(pages[i].key)) position++;
      const next = arrange(pages, keys, position);
      if (next.every((page, i) => page === pages[i])) return;
      replace(next, { keys, anchor: key });
      pendingFocus.current = key;
      setFocusedKey(key);
      reveal(key);
    },
  });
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
  function addFiles(files: File[]) {
    if (!files.length) return;
    run(async (signal) => {
      const added = new Map<string, Source>();
      const add: Page[] = [];
      const opened: LocalPDF[] = [];
      try {
        for (const file of files) {
          setStatus('Opening ' + file.name);
          if (!file.size) throw new Error(file.name + ' is empty.');
          const pdf = await openLocalPDF(file, signal);
          opened.push(pdf);
          signal.throwIfAborted();
          if (pages.length + add.length + pdf.count > maxPages)
            throw new Error('Choose fewer pages. The library limit is 20,000.');
          const key = 'file/' + nextKey.current++;
          added.set(key, { file, pdf, name: file.name });
          for (let n = 1; n <= pdf.count; n++) add.push({ key: nextKey.current++, source: key, page: n });
        }
        if (!add.length) throw new Error('No pages found in these PDFs.');
        if (insert(add)) {
          setSources((current) => new Map([...current, ...added]));
          for (const pdf of opened) locals.current.add(pdf);
          opened.length = 0;
        }
      } finally {
        for (const pdf of opened) pdf.dispose();
      }
    });
  }
  function addCollection() {
    run(async (signal) => {
      const collection = readCollection(session.library);
      if (!collection.length) {
        setStatus('No collected pages.');
        return;
      }
      setStatus('Opening collected pages');
      const added = new Map<string, Source>();
      const documents = new Map<string, Notebook | null>();
      const add: Page[] = [];
      const missing: string[] = [];
      for (const entry of collection) {
        let book = documents.get(entry.id);
        if (book === undefined) {
          const item = session.library.docs.get(entry.id);
          book = item && !item.trash && item.kind !== 'folder' ? await session.open(entry.id) : null;
          signal.throwIfAborted();
          documents.set(entry.id, book);
        }
        const number = book && resolveCollectedPage(entry, book);
        if (!number || !book) {
          missing.push(entry.name + ' p. ' + entry.page);
          continue;
        }
        const source = remoteKey(book);
        added.set(source, { name: book.name, doc: book });
        add.push({ key: nextKey.current++, source, page: number });
      }
      if (add.length && !insert(add)) return;
      setSources((current) => new Map([...current, ...added]));
      setStatus(
        missing.length
          ? 'Unavailable: ' +
              missing.slice(0, 3).join(', ') +
              (missing.length > 3 ? ' and ' + (missing.length - 3) + ' more.' : '.')
          : '',
      );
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
  function apply() {
    if (tool === 'interleave') {
      if (!fronts || !backs) return;
      const a = fronts.pages,
        backsInOrder = backs.pages;
      const b = reverse ? [...backsInOrder].reverse() : backsInOrder;
      const mixed: Page[] = [];
      for (let i = 0; i < Math.max(a.length, b.length); i++) {
        if (a[i]) mixed.push(a[i]);
        if (b[i]) mixed.push(b[i]);
      }
      const selectedSource = (p: Page) =>
        byVersion.get(p.source) === fronts || byVersion.get(p.source) === backs;
      const at = pages.findIndex(selectedSource);
      replace([...pages.slice(0, at), ...mixed, ...pages.slice(at).filter((p) => !selectedSource(p))], {
        keys: new Set(mixed.map((p) => p.key)),
        anchor: mixed.at(-1)!.key,
      });
      reveal(mixed[0].key);
      setTool('arrange');
      return;
    }
    if (tool === 'annotated') {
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
      return;
    }
    if (!picked.size) return;
    if (tool === 'crop' && validCrop) {
      replace(
        pages.map((p) => (picked.has(p.key) ? { ...p, crop: { ...crop } } : p)),
        selection,
      );
    } else if (tool === 'notes') {
      const next = pages.flatMap((p) =>
        picked.has(p.key) ? [p, { ...p, key: nextKey.current++, note }] : [p],
      );
      if (!replace(next, selection)) return;
    } else if (tool === 'split') {
      const eligible = pages.filter((p) => picked.has(p.key) && !p.note && !p.split);
      if (!eligible.length) {
        setError('Select a full page to split.');
        return;
      }
      const keys = new Set(eligible.map((p) => p.key));
      const output = pages.flatMap((p) => {
        if (!keys.has(p.key)) return [p];
        const base = fullCrop(p, p.crop);
        const midpoint = (100 + base.left - base.right) / 2;
        const halves: Page[] = [
          { ...p, split: 'left', crop: undefined, bounds: { ...base, right: 100 - midpoint } },
          {
            ...p,
            key: nextKey.current++,
            split: 'right',
            crop: undefined,
            bounds: { ...base, left: midpoint },
          },
        ];
        return halves;
      });
      if (!replace(output, selection)) return;
    } else return;
    setTool('arrange');
  }
  async function assemblePDF(output: Page[], signal: AbortSignal) {
    if (prepared.current?.pages === output) return prepared.current;
    const warnings = new Set<string>();
    const data = new Map<string, Blob>();
    const remapped = new Map<string, { source: string; number: (original: number) => number }>();
    for (const group of groups) {
      signal.throwIfAborted();
      if ('file' in group.source) {
        data.set(group.id, group.source.file);
        continue;
      }
      const book = group.source.doc;
      setStatus('Preparing ' + book.name);
      const numbers = [...new Set(group.pages.map((page) => page.page))].sort((a, b) => a - b);
      const result = await exportDocument(session.library, book.entry, book.book, 'pdf', numbers, signal);
      data.set(group.id, result.blob);
      for (const warning of result.warnings) warnings.add(warning);
      const compact = new Map(numbers.map((n, i) => [n, i + 1]));
      for (const key of group.keys) remapped.set(key, { source: group.id, number: (n) => compact.get(n)! });
    }
    setStatus('Building PDF');
    const plan: OutputPage[] = output.map((p) => {
      const location = remapped.get(p.source);
      return {
        source: location?.source ?? p.source,
        page: location?.number(p.page) ?? p.page,
        note: p.note,
        crop: p.bounds || p.crop ? fullCrop(p, p.crop) : undefined,
      };
    });
    const blob = await buildPDF(data, plan, signal);
    signal.throwIfAborted();
    const result = { pages: output, blob, warnings: [...warnings] };
    if (blob.size <= 64 * 1024 * 1024) prepared.current = result;
    return result;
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
    // Downloading directly from the crop preview uses the visible margins.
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
      const { blob, warnings } = await assemblePDF(output, signal);
      setRenderWarnings(warnings);
      await session.requireCurrent();
      signal.throwIfAborted();
      if (save) {
        setSaving(true);
        setStatus('Sending encrypted PDF…');
        await session.upload(
          new File([blob], filename, { type: 'application/pdf' }),
          doc.entry.parent,
          signal,
        );
        signal.throwIfAborted();
        setStatus('Sent for approval on your tablet.');
      } else {
        const url = URL.createObjectURL(blob);
        const a = document.createElement('a');
        a.href = url;
        a.download = filename;
        document.body.append(a);
        a.click();
        a.remove();
        window.setTimeout(() => URL.revokeObjectURL(url), 60_000);
        setStatus('Download started.');
      }
    });
  }
  function navigateCards(e: KeyboardEvent<HTMLButtonElement>, index: number) {
    if (e.altKey || e.ctrlKey || e.metaKey) return;
    const jump = cols * Math.max(1, Math.floor(viewport.height / rowHeight));
    const steps: Record<string, number> = {
      ArrowLeft: index - 1,
      ArrowRight: index + 1,
      ArrowUp: index - cols,
      ArrowDown: index + cols,
      PageUp: index - jump,
      PageDown: index + jump,
      Home: 0,
      End: pages.length - 1,
    };
    if (e.key === ' ' && e.shiftKey) {
      e.preventDefault();
      choose(pages[index], true);
    } else if (Object.hasOwn(steps, e.key)) {
      e.preventDefault();
      const next = pages[Math.max(0, Math.min(pages.length - 1, steps[e.key]))];
      pendingFocus.current = next.key;
      setFocusedKey(next.key);
      reveal(next.key);
    }
  }
  function dragFiles(e: DragEvent) {
    return e.dataTransfer.types.includes('Files');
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
  const selectionText = picked.size + ' selected';
  const canApply =
    tool === 'interleave'
      ? !!backs
      : tool === 'annotated'
        ? groups.some((g) => 'doc' in g.source)
        : picked.size > 0 && (tool !== 'crop' || validCrop);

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
        <legend className='la-sr-only'>Page tools</legend>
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
        <button
          className='rd-button'
          onClick={() => fileInput.current?.click()}
          title={anchorIndex < 0 ? 'Append PDFs' : 'Insert PDFs after page ' + (anchorIndex + 1)}
        >
          <FilePlus2 aria-hidden='true' /> Add PDF
        </button>
        <button className='rd-button' onClick={addCollection}>
          Add collected
        </button>
        <select aria-label='Page tool' value={tool} onChange={(e) => pickTool(e.target.value as Tool)}>
          <option value='arrange'>Arrange pages</option>
          <option value='crop'>Crop margins</option>
          <option value='notes'>Insert note pages</option>
          <option value='split'>Split spreads</option>
          <option value='interleave'>Interleave scans</option>
          <option value='annotated'>Select annotated</option>
        </select>
        <button
          className='rd-icon'
          aria-label='Undo last edit'
          title='Undo last edit'
          disabled={!last}
          onClick={() => {
            const previous = last!;
            pruneSources(previous.pages, []);
            setPages(previous.pages);
            setSelection(previous.selection);
            reveal(previous.selection.anchor);
            setLast(null);
            setError('');
            setStatus('');
          }}
        >
          <Undo2 aria-hidden='true' />
        </button>
      </fieldset>
      <fieldset className='pdf-actions' disabled={busy}>
        <legend className='la-sr-only'>Selection actions</legend>
        {tool !== 'interleave' && tool !== 'annotated' && (
          <>
            <span className='pdf-count'>{selectionText}</span>
            <button
              type='button'
              onClick={() =>
                setSelection({ keys: new Set(pages.map((p) => p.key)), anchor: selection.anchor })
              }
              disabled={!pages.length || picked.size === pages.length}
            >
              Select all
            </button>
            <button
              type='button'
              onClick={() => setSelection({ keys: new Set(), anchor: selection.anchor })}
              disabled={!picked.size}
            >
              Clear
            </button>
          </>
        )}
        {tool === 'arrange' ? (
          <>
            <label>
              Move to{' '}
              <input
                type='number'
                min='1'
                max={pages.length - picked.size + 1}
                placeholder='#'
                value={position}
                aria-label='Destination page position'
                onChange={(e) => setPosition(e.target.value)}
              />
            </label>
            <button
              type='button'
              disabled={
                !picked.size ||
                !Number.isInteger(Number(position)) ||
                +position < 1 ||
                +position > pages.length - picked.size + 1
              }
              onClick={() => {
                replace(arrange(pages, picked, +position - 1), selection);
                reveal(pages.find((p) => picked.has(p.key))!.key);
                setPosition('');
              }}
            >
              Move
            </button>
            <button
              type='button'
              disabled={!picked.size || picked.size === pages.length}
              onClick={() => {
                replace(
                  pages.filter((p) => picked.has(p.key)),
                  selection,
                );
                reveal(selection.anchor);
              }}
            >
              Keep selected
            </button>
            <button
              type='button'
              disabled={!picked.size}
              onClick={() => {
                const remaining = pages.filter((p) => !picked.has(p.key));
                const nearest = remaining[Math.max(0, Math.min(remaining.length - 1, anchorIndex))];
                replace(remaining, { keys: new Set(), anchor: nearest?.key ?? 0 });
              }}
            >
              Remove
            </button>
          </>
        ) : (
          <>
            {tool === 'crop' &&
              sides.map((side) => (
                <label key={side}>
                  {side[0].toUpperCase() + side.slice(1)}
                  <input
                    aria-label={side + ' margin percent'}
                    type='number'
                    min='0'
                    max='99'
                    step='0.5'
                    value={Number.isNaN(crop[side]) ? '' : crop[side]}
                    onChange={(e) => setCrop({ ...crop, [side]: e.currentTarget.valueAsNumber })}
                  />
                  %
                </label>
              ))}
            {tool === 'notes' && (
              <select
                aria-label='Note paper'
                value={note}
                onChange={(e) => setNote(e.target.value as typeof note)}
              >
                <option value='lined'>Lined paper</option>
                <option value='blank'>Blank paper</option>
              </select>
            )}
            {tool === 'interleave' && (
              <>
                {groups.length < 2 ? (
                  <span>Add a second PDF to interleave scans.</span>
                ) : (
                  <>
                    <label>
                      Fronts{' '}
                      <select
                        aria-label='Fronts'
                        value={fronts.id}
                        onChange={(e) => setFront(e.target.value)}
                      >
                        {groups.map((g) => (
                          <option key={g.id} value={g.id}>
                            {g.source.name}
                          </option>
                        ))}
                      </select>
                    </label>
                    <label>
                      Backs{' '}
                      <select aria-label='Backs' value={backs?.id} onChange={(e) => setBack(e.target.value)}>
                        {groups
                          .filter((g) => g !== fronts)
                          .map((g) => (
                            <option key={g.id} value={g.id}>
                              {g.source.name}
                            </option>
                          ))}
                      </select>
                    </label>
                    <label>
                      <input
                        type='checkbox'
                        checked={reverse}
                        onChange={(e) => setReverse(e.target.checked)}
                      />{' '}
                      Reverse backs
                    </label>
                  </>
                )}
              </>
            )}
            {tool === 'annotated' && (
              <>
                <label>
                  <input type='checkbox' checked={before} onChange={(e) => setBefore(e.target.checked)} />{' '}
                  Page before
                </label>
                <label>
                  <input type='checkbox' checked={after} onChange={(e) => setAfter(e.target.checked)} /> Page
                  after
                </label>
              </>
            )}
            <button type='button' className='pdf-action-apply' disabled={!canApply} onClick={apply}>
              {
                {
                  crop: 'Apply crop',
                  notes: 'Insert after selected',
                  split: 'Split selected',
                  interleave: 'Interleave',
                  annotated: 'Select pages',
                }[tool]
              }
            </button>
          </>
        )}
      </fieldset>
      <div
        ref={scroller}
        className='pdf-page-scroll'
        aria-label='Output pages'
        tabIndex={pages.length ? -1 : 0}
        data-reordering={moving ? '' : undefined}
      >
        {!pages.length && <p className='pdf-empty'>Add a PDF or collected pages.</p>}
        <div className='pdf-page-space' style={{ height: Math.ceil(pages.length / cols) * rowHeight }}>
          <div
            className='pdf-page-grid'
            style={{
              gridTemplateColumns: 'repeat(' + cols + ', minmax(0, 1fr))',
              gridAutoRows: rowHeight,
              paddingInline: pageGridInset,
              top: Math.floor(firstIndex / cols) * rowHeight,
            }}
          >
            {slice.map((page, index) => {
              const source = sources.get(page.source)!;
              const number = page.page;
              const label = pageLabel(page, source);
              return (
                <button
                  type='button'
                  key={page.key}
                  className='pdf-page'
                  aria-pressed={picked.has(page.key)}
                  data-output-key={page.key}
                  tabIndex={page.key === focusKey ? 0 : -1}
                  onFocus={() => setFocusedKey(page.key)}
                  onKeyDown={(e) => navigateCards(e, firstIndex + index)}
                  aria-label={'Output page ' + (firstIndex + index + 1) + ': ' + label}
                  disabled={busy}
                  data-moving={moving?.has(page.key) ? '' : undefined}
                  onClick={(e) => choose(page, e.shiftKey)}
                >
                  {pages.length > 1 && (
                    <span className='pdf-page-grip' title='Drag to reorder' aria-hidden='true'>
                      <GripVertical />
                    </span>
                  )}
                  <Preview
                    page={page}
                    source={source}
                    queue={previewQueue}
                    draft={tool === 'crop' && picked.has(page.key) && validCrop ? crop : undefined}
                  />
                  <span className='pdf-page-caption'>
                    <b>{firstIndex + index + 1}</b>
                    <span className='pdf-source-name' title={label}>
                      {page.note ? label : source.name}
                    </span>
                    {!page.note && (
                      <span className='pdf-source-page'>
                        p. {number ?? page.page}
                        {page.split ? ' ' + page.split : ''}
                      </span>
                    )}
                    <span className='rd-picker-check' aria-hidden='true'>
                      {picked.has(page.key) && <Check />}
                    </span>
                  </span>
                </button>
              );
            })}
          </div>
          <div
            ref={marker}
            className='pdf-drop-line'
            style={cols === 1 ? { height: 3, width: 'calc(100% - 16px)' } : { height: rowHeight - 8 }}
            hidden
            aria-hidden='true'
          />
        </div>
      </div>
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
            <button
              type='button'
              className='rd-button'
              onClick={() => {
                running.current?.abort();
                running.current = null;
                setBusy(false);
                setStatus('Canceled.');
              }}
            >
              Cancel
            </button>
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
          <button
            type='button'
            className='rd-button'
            disabled={busy || !pages.length || !name.trim()}
            onClick={() => exportPDF(true)}
          >
            Save to Library
          </button>
          <button
            type='button'
            className='rd-primary'
            disabled={busy || !pages.length || !name.trim()}
            onClick={() => exportPDF(false)}
          >
            Download PDF
          </button>
        </div>
      </footer>
    </div>
  );
}
