import { Button } from '@/components/ui/button';
import { useId, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react';
import './collection.css';
import { flushSync } from 'react-dom';
import { Bookmark, Layers, X } from 'lucide-react';
import type { Library } from '../library/types';
import type { CollectionDocument } from './sources';
import {
  readCollection,
  removeCollectedPage,
  resolveCollectedPage,
  subscribeCollection,
  toggleCollectedPage,
  type CollectedPage,
} from './pageCollection';

function CollectionList({
  pages,
  doc,
  remove,
}: {
  pages: CollectedPage[];
  doc: CollectionDocument;
  remove: (entry: CollectedPage) => void;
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
  function focus(index: number) {
    flushSync(() => setFocused(pages[index]));
    scroller.current?.querySelector<HTMLButtonElement>('[data-row="' + index + '"]')?.focus();
  }
  return (
    <div className='rd-collection-scroll' ref={scroller}>
      <ul style={{ height: 'calc(var(--collection-row-height) * ' + pages.length + ')' }}>
        {visible.map((i) => {
          const entry = pages[i];
          const number = entry.id === doc.id ? resolveCollectedPage(entry, doc) : entry.page;
          return (
            <li
              key={JSON.stringify([entry.id, entry.version, entry.page])}
              style={{ top: 'calc(var(--collection-row-height) * ' + i + ')' }}
              aria-posinset={i + 1}
              aria-setsize={pages.length}
            >
              <span title={entry.name}>{entry.name}</span>
              <small>{number === null ? 'Unavailable' : 'p. ' + number}</small>
              <Button
                variant='ghost'
                size='icon'
                type='button'

                data-row={i}
                onFocus={() => setFocused(entry)}
                aria-label={'Remove ' + entry.name + ', page ' + (number ?? entry.page)}
                onKeyDown={(e) => {
                  let next = i;
                  if (e.key === 'Home') next = 0;
                  else if (e.key === 'End') next = pages.length - 1;
                  else if (e.key === 'ArrowDown' || (e.key === 'Tab' && !e.shiftKey)) next++;
                  else if (e.key === 'ArrowUp' || (e.key === 'Tab' && e.shiftKey)) next--;
                  else return;
                  if (next < 0 || next >= pages.length || e.ctrlKey || e.metaKey || e.altKey) return;
                  e.preventDefault();
                  focus(next);
                }}
                onClick={() => {
                  if (pages.length > 1) focus(i + 1 < pages.length ? i + 1 : i - 1);
                  remove(entry);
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
  open,
}: {
  session: Library;
  doc: CollectionDocument;
  page: number;
  open: () => void;
}) {
  const pages = useSyncExternalStore(subscribeCollection, () => readCollection(session));
  const marked = useMemo(() => {
    const numbers = new Set<number>();
    for (const entry of pages) {
      const n = resolveCollectedPage(entry, doc);
      if (n !== null) numbers.add(n);
    }
    return numbers;
  }, [pages, doc]);
  const checked = marked.has(page);
  const label = checked ? 'Remove page ' + page + ' from collection' : 'Collect page ' + page;
  const id = useId();
  const mark = useRef<HTMLButtonElement>(null);
  const [expanded, setExpanded] = useState(false);
  useLayoutEffect(() => {
    if (!pages.length && expanded) {
      mark.current?.focus({ preventScroll: true });
    }
  }, [pages.length, expanded]);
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
        onClick={() => toggleCollectedPage(session, doc, page)}
      >
        <Bookmark />
      </Button>
      {pages.length > 0 && (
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
              <strong>Collected pages</strong>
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
            {expanded && (
              <CollectionList
                pages={pages}
                doc={doc}
                remove={(entry) => removeCollectedPage(session, entry)}
              />
            )}
          </section>
        </>
      )}
    </div>
  );
}
