import type { RmPoint } from 'remarkable-rm';

const salt = 0x686169726c696e65n;
function mix(value: bigint) {
  let n = BigInt.asUintN(64, value);
  n = BigInt.asUintN(64, (n ^ (n >> 30n)) * 0xbf58476d1ce4e5b9n);
  n = BigInt.asUintN(64, (n ^ (n >> 27n)) * 0x94d049bb133111ebn);
  return n ^ (n >> 31n);
}
function noise(seed: bigint, cell: number) {
  return Number(mix(seed ^ BigInt(cell)) >> 11n) / 2 ** 53;
}
function smooth(n: number) {
  const v = Math.min(1, Math.max(0, n));
  return v * v * (3 - 2 * v);
}

// Match the desktop ink.rs stencil in paper units. The page shares a budget
// for mask cells and segment scans, even when the final path is too large.
export function ballpointMask(
  points: RmPoint[],
  widths: number[],
  modern: boolean,
  budget = { remaining: 64 << 20 },
): string | null {
  if (!points.length) return null;
  let left = Infinity,
    top = Infinity,
    right = -Infinity,
    bottom = -Infinity;
  for (const [i, p] of points.entries()) {
    const radius = widths[i] / 2 + 1;
    left = Math.min(left, Math.floor(p.x - radius));
    top = Math.min(top, Math.floor(p.y - radius));
    right = Math.max(right, Math.ceil(p.x + radius));
    bottom = Math.max(bottom, Math.ceil(p.y + radius));
  }
  const width = right - left,
    height = bottom - top;
  const area = width * height;
  if (area > 8_388_608 || area > budget.remaining) return null;
  budget.remaining -= area;
  const mask = new Uint8Array(area);
  const tracks = new Map<number, { seed: bigint; phase: number; values: Map<number, number> }>();
  function hair(distance: number, across: number) {
    const track = Math.floor(across);
    let row = tracks.get(track);
    if (!row) {
      const seed = mix(BigInt(track) + salt);
      row = { seed, phase: noise(seed, -(2 ** 40)), values: new Map() };
      tracks.set(track, row);
    }
    const at = distance / 40 + row.phase,
      cell = Math.floor(at);
    let a = row.values.get(cell),
      b = row.values.get(cell + 1);
    if (a === undefined) row.values.set(cell, (a = noise(row.seed, cell)));
    if (b === undefined) row.values.set(cell + 1, (b = noise(row.seed, cell + 1)));
    return a + (b - a) * smooth(at - cell);
  }
  let distance = 0;
  for (let i = 1; i < points.length; i++) {
    const a = points[i - 1],
      b = points[i],
      dx = b.x - a.x,
      dy = b.y - a.y;
    // kurbo normalizes by multiplying by the reciprocal. Rounding here
    // affects which track floor(across) selects on exact grid boundaries.
    const len = Math.sqrt(dx * dx + dy * dy);
    if (len < 1e-6) continue;
    const inverse = 1 / len,
      ux = dx * inverse,
      uy = dy * inverse;
    const ra = widths[i - 1] / 2,
      rb = widths[i] / 2,
      radius = Math.max(ra, rb);
    const x0 = Math.max(left, Math.ceil(Math.min(a.x, b.x) - radius - 0.5)),
      x1 = Math.min(right - 1, Math.floor(Math.max(a.x, b.x) + radius - 0.5));
    const y0 = Math.max(top, Math.ceil(Math.min(a.y, b.y) - radius - 0.5)),
      y1 = Math.min(bottom - 1, Math.floor(Math.max(a.y, b.y) + radius - 0.5));
    // A sub-unit segment can pass between two entire rows or columns.
    if (x1 < x0 || y1 < y0) {
      distance += len;
      continue;
    }
    const work = (x1 - x0 + 1) * (y1 - y0 + 1);
    if (work > budget.remaining) return null;
    budget.remaining -= work;
    const pa = modern ? a.pressure / 255 : a.pressure,
      pb = modern ? b.pressure / 255 : b.pressure,
      sa = modern ? a.speed : a.speed * 4,
      sb = modern ? b.speed : b.speed * 4;
    for (let y = y0; y <= y1; y++) {
      for (let x = x0; x <= x1; x++) {
        const index = (y - top) * width + x - left;
        if (mask[index]) continue;
        const cx = x + 0.5 - a.x,
          cy = y + 0.5 - a.y,
          along = cx * ux + cy * uy;
        const t = Math.min(1, Math.max(0, along / len));
        const r = ra + (rb - ra) * t;
        if ((cx - t * dx) ** 2 + (cy - t * dy) ** 2 > r * r) continue;
        const pressure = pa + (pb - pa) * t;
        const speed = sa + (sb - sa) * t;
        const coverage = (0.55 + 0.45 * smooth(pressure / 0.5)) * (1 - 0.15 * smooth((speed - 24) / 136));
        if (coverage >= 1 || hair(distance + along, ux * cy - uy * cx) < coverage) mask[index] = 1;
      }
    }
    distance += len;
  }
  // Encode inked scanline runs as rectangles. Both SVG and PDF can clip
  // against these runs without rasterizing the page or decoding an image per pen stroke.
  const runs: string[] = [];
  let pathLength = 0;
  for (let y = 0; y < height; y++) {
    for (let x = 0; x < width;) {
      if (!mask[y * width + x]) {
        x++;
        continue;
      }
      const start = x++;
      while (x < width && mask[y * width + x]) x++;
      const w = x - start;
      const run = 'M' + (left + start) + ' ' + (top + y) + 'h' + w + 'v1h-' + w + 'z';
      pathLength += run.length;
      if (pathLength > 2 << 20) return null;
      runs.push(run);
    }
  }
  return runs.join('');
}
