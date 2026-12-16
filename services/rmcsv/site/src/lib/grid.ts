// One-based position in a paginated list or grid.
export function moveInGrid(
  key: string,
  position: number,
  count: number,
  columns: number,
  visibleRows: number,
) {
  const jump = columns * Math.max(1, Math.floor(visibleRows));
  switch (key) {
    case 'Home':
      return 1;
    case 'End':
      return count;
    case 'ArrowLeft':
      return Math.max(1, position - 1);
    case 'ArrowRight':
      return Math.min(count, position + 1);
    case 'ArrowUp':
      return Math.max(1, position - columns);
    case 'ArrowDown':
      return Math.min(count, position + columns);
    case 'PageUp':
      return Math.max(1, position - jump);
    case 'PageDown':
      return Math.min(count, position + jump);
    default:
      return undefined;
  }
}

export function revealThumbnail(el: HTMLElement, page: number, columns: number, rowHeight: number) {
  const top = Math.floor((page - 1) / columns) * rowHeight;
  if (top < el.scrollTop) el.scrollTop = top;
  else if (top + rowHeight > el.scrollTop + el.clientHeight)
    el.scrollTop = top - Math.max(0, el.clientHeight - rowHeight);
}
