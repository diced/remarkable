// Alternating endpoints mark selected runs: [2, 5, 8, 9] means pages 2–4 and 8.
// A contiguous selection uses two endpoints even in a 20,000-page notebook.
export class PageSelection {
  static readonly empty = new PageSelection([]);
  readonly size: number;

  constructor(private readonly endpoints: readonly number[]) {
    let size = 0;
    for (let i = 0; i < endpoints.length; i += 2) size += endpoints[i + 1] - endpoints[i];
    this.size = size;
  }

  private endpointAfter(page: number) {
    let first = 0;
    let last = this.endpoints.length;
    while (first < last) {
      const mid = Math.floor((first + last) / 2);
      if (this.endpoints[mid] <= page) first = mid + 1;
      else last = mid;
    }
    return first;
  }

  has(page: number) {
    return this.endpointAfter(page) % 2 === 1;
  }

  setRange(page: number, anchor: number, add: boolean) {
    const first = Math.min(page, anchor);
    const end = Math.max(page, anchor) + 1;
    const left = this.endpointAfter(first - 1);
    const right = this.endpointAfter(end);
    const next = this.endpoints.slice(0, left);
    // Keep the membership outside [first, end) and replace the entire interior.
    if ((left % 2 === 1) !== add) next.push(first);
    if ((right % 2 === 1) !== add) next.push(end);
    return new PageSelection(next.concat(this.endpoints.slice(right)));
  }

  remap(oldOrder: string[], newOrder: string[]): PageSelection {
    const remaining = new Set<string>();
    for (const page of this) remaining.add(oldOrder[page - 1]);
    const endpoints: number[] = [];
    for (let page = 1; page <= newOrder.length && remaining.size; page++) {
      if (!remaining.delete(newOrder[page - 1])) continue;
      appendRange(endpoints, page, page + 1);
    }
    return new PageSelection(endpoints);
  }

  toText() {
    const parts: string[] = [];
    for (let i = 0; i < this.endpoints.length; i += 2) {
      const first = this.endpoints[i];
      const last = this.endpoints[i + 1] - 1;
      parts.push(first === last ? String(first) : first + '-' + last);
    }
    return parts.join(',');
  }

  *[Symbol.iterator]() {
    for (let i = 0; i < this.endpoints.length; i += 2) {
      for (let n = this.endpoints[i]; n < this.endpoints[i + 1]; n++) yield n;
    }
  }
}

// The caller supplies runs in ascending start order. Endpoints are exclusive.
function appendRange(endpoints: number[], first: number, end: number) {
  const last = endpoints.length - 1;
  if (last >= 0 && first <= endpoints[last]) endpoints[last] = Math.max(endpoints[last], end);
  else endpoints.push(first, end);
}

// Use the whole number even when a digit in the middle of the range was edited.
export function pageAtCaret(text: string, caret: number) {
  let start = caret,
    end = caret;
  while (start > 0 && /\d/.test(text[start - 1])) start--;
  while (end < text.length && /\d/.test(text[end])) end++;
  if (start < end && end - start <= 5) return Number(text.slice(start, end));
}

export function parsePages(value: string, count: number): PageSelection | string {
  if (value.length > 120_000) return 'Shorten the range or use All pages.';
  const input = value.trim();
  if (!input) return PageSelection.empty;
  if (input.toLowerCase() === 'all') return count ? new PageSelection([1, count + 1]) : PageSelection.empty;
  if (/[,–—-]$/.test(input)) return 'Finish the page range.';
  const bounds: [number, number][] = [];
  for (const part of value.split(',')) {
    const match = /^\s*(\d{1,5})(?:\s*[-–—]\s*(\d{1,5}))?\s*$/.exec(part);
    if (!match) return 'Use commas and dashes, like 1, 3-5.';
    const first = Number(match[1]);
    const last = Number(match[2] || match[1]);
    if (first < 1 || first > count || last < 1 || last > count)
      return count === 1 ? 'This document has one page.' : 'Use page numbers from 1 to ' + count + '.';
    if (last < first) return 'Put the smaller page number first.';
    bounds.push([first, last]);
  }
  bounds.sort((a, b) => a[0] - b[0]);
  const endpoints: number[] = [];
  for (const [first, last] of bounds) appendRange(endpoints, first, last + 1);
  return new PageSelection(endpoints);
}

export function annotatedSelection(pages: readonly number[], count: number, before: boolean, after: boolean) {
  const endpoints: number[] = [];
  for (const page of pages) {
    const first = before && page > 1 ? page - 1 : page;
    const last = after && page < count ? page + 1 : page;
    appendRange(endpoints, first, last + 1);
  }
  return new PageSelection(endpoints);
}
