import { Button } from '@/components/ui/button';
import {
  type KeyboardEvent,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from 'react';
import './collection.css';
import { flushSync } from 'react-dom';
import { Bookmark, Layers, X } from 'lucide-react';
import type { Library } from '../library/types';
import type { CollectionDocument } from './sources';
import { collectionLimit, resolveCollectedPage, type CollectedPage } from './pageCollection';

function CollectionList({
  pages,
  doc,
  session,
  jump,
}: {
  pages: CollectedPage[];
  doc: CollectionDocument;
  session: Library;
  jump: (page: number) => void;
}) {
  const scroller = useRef<HTMLDivElement>(null);
  const [view, setView] = useState({ first: 0, count: 16 });
  const [focused, setFocused] = useState<CollectedPage | null>(null);
  const focusedIndex = useMemo(() => (focused ? pages.indexOf(focused) : -1), [focused, pages]);
  useLayoutEffect(() => {
    const el = scroller.current!;
    function measure() {
      const height = el.querySelector('li')?.getBoundingClientRect().height;
      if (!height) return;
      const first = Math.max(0, Math.floor(el.scrollTop / height) - 2);
      const count = Math.ceil(el.clientHeight / height) + 5;
      setView((prev) => (prev.first === first && prev.count === count ? prev : { first, count }));
    }
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    el.addEventListener('scroll', measure, { passive: true });
    measure();
    return () => {
      observer.disconnect();
      el.removeEventListener('scroll', measure);
    };
  }, []);

  const first = Math.min(view.first, Math.max(0, pages.length - view.count));
  const end = Math.min(first + view.count, pages.length);
  const visible = Array.from({ length: end - first }, (_, i) => i + first);
  // Retain the active button if a pointer scrolls the rest of its row out of view.
  if (focusedIndex >= 0 && focusedIndex < first) visible.unshift(focusedIndex);
  if (focusedIndex >= end) visible.push(focusedIndex);
  function focus(index: number, remove: boolean) {
    flushSync(() => setFocused(pages[index]));
    const row = scroller.current?.querySelector('[data-row="' + index + '"]');
    row?.querySelector<HTMLElement>(remove ? 'button' : 'a[href],button')?.focus();
  }
  return (
    <div className='rd-collection-scroll' ref={scroller}>
      <ul style={{ height: 'calc(var(--collection-row-height) * ' + pages.length + ')' }}>
        {visible.map((i) => {
          const entry = pages[i];
          const file = session.docs.get(entry.id);
          const name = file?.title ?? 'Unavailable document';
          const number =
            !file || file.trash ? null : entry.id === doc.id ? resolveCollectedPage(entry, doc) : entry.page;
          function move(e: KeyboardEvent<HTMLElement>) {
            if (e.ctrlKey || e.metaKey || e.altKey) return;
            const remove = e.currentTarget.tagName === 'BUTTON';
            // Let Tab move between controls on this row. Adjacent rows can be offscreen.
            if (e.key === 'Tab' && number && e.shiftKey === remove) return;
            let next = i;
            if (e.key === 'Home') next = 0;
            else if (e.key === 'End') next = pages.length - 1;
            else if (e.key === 'ArrowDown' || (e.key === 'Tab' && !e.shiftKey)) next++;
            else if (e.key === 'ArrowUp' || (e.key === 'Tab' && e.shiftKey)) next--;
            else return;
            if (next < 0 || next >= pages.length) return;
            e.preventDefault();
            focus(next, e.key === 'Tab' ? e.shiftKey : remove);
          }
          return (
            <li
              key={entry.id + '/' + entry.pageId + '/' + entry.page}
              style={{ top: 'calc(var(--collection-row-height) * ' + i + ')' }}
              aria-posinset={i + 1}
              aria-setsize={pages.length}
              data-row={i}
            >
              <a
                className='flex h-full min-w-0 flex-1 items-center gap-2 rounded-sm px-1 hover:bg-accent focus-visible:outline-ring aria-disabled:pointer-events-none'
                aria-disabled={!number}
                onKeyDown={move}
                onFocus={() => setFocused(entry)}
                href={number ? '#doc/' + entry.id + '?sheet=' + encodeURIComponent(entry.pageId) : undefined}
                onClick={(e) => {
                  if (e.metaKey || e.ctrlKey || e.altKey || e.shiftKey || number === null) return;
                  e.currentTarget.closest<HTMLElement>('[popover]')?.hidePopover();
                  if (entry.id === doc.id) {
                    e.preventDefault();
                    jump(number);
                  }
                }}
              >
                <span title={name}>{name}</span>
                <small>{number === null ? 'Unavailable' : 'p. ' + number}</small>
              </a>
              <Button
                variant='ghost'
                size='icon'
                type='button'
                onKeyDown={move}
                onFocus={() => setFocused(entry)}
                aria-label={'Remove ' + name + ', page ' + (number ?? entry.page)}
                onClick={() => {
                  if (pages.length > 1) focus(i + 1 < pages.length ? i + 1 : i - 1, true);
                  session.collection.remove(entry);
                }}
              >
                <X />
              </Button>
            </li>
          );
        })}
      </ul>
    </div>
  );
}

export default function CollectPage({
  session,
  doc,
  page,
  jump,
  open,
}: {
  session: Library;
  doc: CollectionDocument;
  page: number;
  jump: (page: number) => void;
  open: () => void;
}) {
  const { collection } = session;
  const pages = useSyncExternalStore(collection.subscribe, collection.snapshot);
  const marked = useMemo(() => {
    const numbers = new Set<number>();
    for (const entry of pages) {
      const n = resolveCollectedPage(entry, doc);
      if (n !== null) numbers.add(n);
    }
    return numbers;
  }, [pages, doc]);
  const checked = marked.has(page);
  const full = !checked && pages.length >= collectionLimit;
  const label = full
    ? 'Collection full. Remove a page to add another.'
    : checked
      ? 'Remove page ' + page + ' from collection'
      : 'Collect page ' + page;
  const id = useId();
  const mark = useRef<HTMLButtonElement>(null);
  const [expanded, setExpanded] = useState(false);
  useLayoutEffect(() => {
    if (!pages.length && expanded) {
      document.getElementById(id)?.hidePopover();
      mark.current?.focus({ preventScroll: true });
    }
  }, [pages.length, expanded, id]);
  return (
    <div className='rd-collection'>
      <Button
        variant='ghost'
        size='icon'
        ref={mark}
        type='button'
        className='rd-toggle'
        aria-pressed={checked}
        aria-label={label}
        title={label}
        disabled={full}
        onClick={() => collection.toggle(doc, page)}
      >
        <Bookmark />
      </Button>
      {(pages.length > 0 || expanded) && (
        <>
          <Button
            variant='ghost'
            size='icon'
            type='button'
            popoverTarget={id}
            aria-label={'Collected pages (' + pages.length + ')'}
            title='Collected pages'
          >
            <Layers />
          </Button>
          <section
            id={id}
            popover='auto'
            className='rd-collection-list'
            aria-label='Collected pages'
            onToggle={(e) => setExpanded(e.newState === 'open')}
          >
            <header>
              <strong>Collected pages ({pages.length})</strong>
              <Button
                variant='outline'
                type='button'
                onClick={() => {
                  document.getElementById(id)?.hidePopover();
                  open();
                }}
              >
                Export collection
              </Button>
            </header>
            {expanded && <CollectionList pages={pages} doc={doc} session={session} jump={jump} />}
          </section>
        </>
      )}
    </div>
  );
}
