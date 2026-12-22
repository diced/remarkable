export type Zoom = 'fit' | 'width' | number;

export interface Size {
  width: number;
  height: number;
}
export interface ReaderViewport extends Size {
  gutter: number;
}
export interface ReadingAnchor {
  page: number;
  x: number;
  y: number;
  gap?: number; // CSS pixels from the edge when the viewport center is between sheets.
}

const fallback: Size = { width: 450, height: 600 };
const maxTrack = 8_000_000;
export const clamp = (value: number, min: number, max: number) => Math.max(min, Math.min(max, value));

const blockSize = 128;
type SizeBlock = readonly (Size | undefined)[];
const emptyBlock: SizeBlock = [];

function sameSize(a: Size | undefined, b: Size) {
  return a?.width === b.width && a.height === b.height;
}

// A measurement replaces one block. The reader can still resolve an anchor in the previous layout.
export class PageSizes {
  constructor(
    readonly blocks: readonly (SizeBlock | undefined)[] = [],
    readonly typical?: Size,
    private readonly lastMeasurement?: Size,
  ) {}

  at(page: number) {
    const i = page - 1;
    return this.blocks[Math.floor(i / blockSize)]?.[i % blockSize] ?? this.typical ?? fallback;
  }

  withPage(page: number, size: Size) {
    const index = Math.floor((page - 1) / blockSize);
    const offset = (page - 1) % blockSize;
    const previous = this.blocks[index] ?? emptyBlock;
    if (sameSize(previous[offset] ?? this.typical, size)) return this;
    const block = previous.slice();
    block[offset] = size;
    const blocks = this.blocks.slice();
    blocks[index] = block;
    // Two different sheets of the same size give the following placeholders a
    // useful default. An unusual cover alone shouldn't size the whole book.
    const typical = this.typical ?? (sameSize(this.lastMeasurement, size) ? size : undefined);
    return new PageSizes(blocks, typical, size);
  }
}

interface ScaledBlock {
  estimate: Size;
  tops: Float64Array;
  widths: Float64Array;
  heights: Float64Array;
  stride: number;
  widest: number;
}

export class PageScale {
  // Each immutable block is scaled once per viewport and zoom. All untouched blocks
  // of the same length share the geometry of the default sheet.
  private readonly measured = new WeakMap<SizeBlock, ScaledBlock>();
  private readonly defaults = new Map<number, ScaledBlock>();

  private readonly availableWidth: number;
  private readonly availableHeight: number;

  constructor(
    readonly view: ReaderViewport,
    readonly zoom: Zoom,
  ) {
    this.availableWidth = Math.max(1, view.width - view.gutter * 2);
    this.availableHeight = Math.max(1, view.height - view.gutter * 2);
  }

  private pixelsPerPoint(natural: Size) {
    if (typeof this.zoom === 'number') return (this.zoom * 4) / 3;
    const fitWidth = this.availableWidth / natural.width;
    return this.zoom === 'width' ? fitWidth : Math.min(fitWidth, this.availableHeight / natural.height);
  }

  zoomLevel(natural: Size) {
    // One PDF point occupies 96 / 72 CSS pixels at 100% zoom.
    return typeof this.zoom === 'number' ? this.zoom : (this.pixelsPerPoint(natural) * 3) / 4;
  }

  size(natural: Size): Size {
    const factor = this.pixelsPerPoint(natural);
    return {
      width: Math.max(1, Math.round(natural.width * factor)),
      height: Math.max(1, Math.round(natural.height * factor)),
    };
  }

  block(sizes: SizeBlock | undefined, count: number, estimate: Size): ScaledBlock {
    const cached = sizes ? this.measured.get(sizes) : this.defaults.get(count);
    if (cached?.tops.length === count && cached.estimate === estimate) return cached;

    const { height, gutter } = this.view;
    const defaultSize = this.size(estimate);
    const tops = new Float64Array(count);
    const widths = new Float64Array(count);
    const heights = new Float64Array(count);
    let stride = 0,
      widest = 0;
    for (let i = 0; i < count; i++) {
      const natural = sizes?.[i];
      const { width: w, height: h } = natural ? this.size(natural) : defaultSize;
      // Even a short sheet needs enough surrounding space to be selected in the viewport.
      const row = Math.max(h, height / 8);
      tops[i] = stride + (row - h) / 2;
      widths[i] = w;
      heights[i] = h;
      stride += row + gutter * 2;
      widest = Math.max(widest, w);
    }
    const block = { estimate, tops, widths, heights, stride, widest };
    if (sizes) this.measured.set(sizes, block);
    else this.defaults.set(count, block);
    return block;
  }
}

// A resize can arrive while the page is still downloading. Fit the canvas to
// the latest viewport at allocation, then keep it only at that pixel width.
export function pendingPageFit(scale: PageScale, ratio: number) {
  let measured: Size | undefined;
  return {
    fitWidth(size: Size) {
      measured = size;
      return scale.size(size).width * ratio;
    },
    resize(next: PageScale) {
      if (next.zoom !== scale.zoom || (measured && next.size(measured).width !== scale.size(measured).width))
        return false;
      scale = next;
      return true;
    },
  };
}

/** Page numbers are one-based throughout. Dimensions are PDF points until scaled here. */
export class PageLayout {
  readonly view: ReaderViewport;
  readonly width: number;
  readonly height: number;
  readonly trackHeight: number;
  private readonly blocks: ScaledBlock[] = [];
  private readonly starts: Float64Array;
  private readonly boundaries: Float64Array;

  constructor(
    readonly count: number,
    scale: PageScale,
    known: PageSizes,
    restored?: ReadingAnchor,
  ) {
    this.view = scale.view;
    const { width, height, gutter } = this.view;
    const blockCount = Math.ceil(count / blockSize);
    this.starts = new Float64Array(blockCount);
    // A boundary bisects the physical gap between the last sheet of one block and the first of the next.
    this.boundaries = new Float64Array(Math.max(0, blockCount - 1));
    const endPadding = (sheetHeight: number) =>
      Math.max(gutter, (height - Math.max(sheetHeight, height / 8)) / 2);
    let top = 0,
      widest = width,
      previousBottom = 0;
    for (let i = 0; i < blockCount; i++) {
      const length = Math.min(blockSize, count - i * blockSize);
      const block = scale.block(known.blocks[i], length, known.typical ?? fallback);
      this.blocks.push(block);
      if (i === 0) top = endPadding(block.heights[0]);
      else this.boundaries[i - 1] = (previousBottom + top + block.tops[0]) / 2;
      this.starts[i] = top;
      previousBottom = top + block.tops[length - 1] + block.heights[length - 1];
      top += block.stride;
      widest = Math.max(widest, block.widest + gutter * 2);
      if (i === blockCount - 1) top += endPadding(block.heights[length - 1]) - gutter * 2;
    }
    // A saved pan may have relied on the width of another sheet that hasn't loaded yet.
    if (restored && typeof scale.zoom === 'number') {
      const page = restored.page - 1;
      const sheetWidth = this.blocks[Math.floor(page / blockSize)].widths[page % blockSize];
      // The viewport center can lie outside a narrow sheet that is still visible.
      // Keep enough track for that pan, bounded to one visible pixel of the sheet.
      const pan = Math.min(sheetWidth * Math.abs(restored.x - 0.5), (width + sheetWidth) / 2 - 1);
      widest = Math.max(widest, Math.ceil(width + pan * 2));
    }
    this.width = widest;
    this.height = Math.max(height, top);
    this.trackHeight = Math.min(this.height, maxTrack);
  }

  bounds(number: number) {
    const i = Math.floor((number - 1) / blockSize),
      offset = (number - 1) % blockSize;
    const block = this.blocks[i],
      width = block.widths[offset];
    return {
      top: this.starts[i] + block.tops[offset],
      left: (this.width - width) / 2,
      width,
      height: block.heights[offset],
    };
  }

  at(y: number) {
    let low = 0,
      high = this.blocks.length - 1;
    while (low < high) {
      const mid = Math.floor((low + high) / 2);
      if (y < this.boundaries[mid]) high = mid;
      else low = mid + 1;
    }
    const index = low,
      block = this.blocks[index];
    const local = y - this.starts[index];
    low = 0;
    high = block.tops.length - 1;
    while (low < high) {
      const mid = Math.floor((low + high) / 2);
      const boundary = (block.tops[mid] + block.heights[mid] + block.tops[mid + 1]) / 2;
      if (local < boundary) high = mid;
      else low = mid + 1;
    }
    return index * blockSize + low + 1;
  }

  anchor(top: number, left: number): ReadingAnchor {
    const y = top + this.view.height / 2;
    const page = this.at(y);
    const box = this.bounds(page);
    const distance = y - box.top;
    const gap = distance - clamp(distance, 0, box.height);
    return {
      page,
      x: (left + this.view.width / 2 - box.left) / box.width,
      y: distance / box.height,
      gap: gap || undefined,
    };
  }

  offset(page: number, anchor?: ReadingAnchor) {
    const box = this.bounds(page);
    let center = box.top + box.height * (anchor?.y ?? 0);
    if (anchor && (anchor.y < 0 || anchor.y > 1)) {
      // Zoom scales the sheet. The gap around it is measured in viewport pixels.
      const above = anchor.y < 0,
        edge = above ? box.top : box.top + box.height;
      let distance = Math.abs(anchor.gap ?? center - edge);
      const neighbor = page + (above ? -1 : 1);
      if (neighbor >= 1 && neighbor <= this.count) {
        const next = this.bounds(neighbor);
        const space = above ? edge - (next.top + next.height) : next.top - edge;
        // A shorter gap and native scroll rounding must still select this sheet.
        distance = Math.min(distance, Math.max(0, space / 2 - 1));
      }
      center = above ? edge - distance : edge + distance;
    }
    // A page jump starts a magnified sheet at its top, or centers it when it fits.
    const top = anchor
      ? center - this.view.height / 2
      : box.top - Math.max(this.view.gutter, (this.view.height - box.height) / 2);
    const left = box.left + box.width * (anchor?.x ?? 0.5) - this.view.width / 2;
    return {
      top: clamp(top, 0, this.height - this.view.height),
      left: clamp(left, 0, this.width - this.view.width),
    };
  }

  // Keep native pixel distances at both ends of a book larger than the browser's scroll track.
  private map(top: number, from: number, to: number) {
    if (from === to) return top;
    const edge = Math.min(this.view.height * 8, Math.min(from, to) / 4);
    if (top <= edge) return top;
    if (top >= from - edge) return to - (from - top);
    return edge + ((top - edge) * (to - 2 * edge)) / (from - 2 * edge);
  }

  toPhysical(top: number) {
    return this.map(top, this.height - this.view.height, this.trackHeight - this.view.height);
  }

  toLogical(top: number) {
    return this.map(top, this.trackHeight - this.view.height, this.height - this.view.height);
  }
}
