import type { RmPoint } from 'remarkable-rm';

const salt = 0x686169726c696e65n;
function mix(value: bigint) {
  let n = BigInt.asUintN(64, value);
  n = BigInt.asUintN(64, (n ^ (n >> 30n)) * 0xbf58476d1ce4e5b9n);
  n = BigInt.asUintN(64, (n ^ (n >> 27n)) * 0x94d049bb133111ebn);
  return n ^ (n >> 31n);
}
function noise(track: number, cell: number) {
  return Number(mix(mix(BigInt(track) + salt) ^ BigInt(cell)) >> 11n) / 2 ** 53;
}
function smooth(n: number) {
  const v = Math.min(1, Math.max(0, n));
  return v * v * (3 - 2 * v);
}

// Ballpoint 2 has longitudinal ink tracks. Sample the same one-unit grid as
// rmrender's streak mask; keep the outline independent so it scales with zoom.
export function ballpointMask(points: RmPoint[], widths: number[], modern: boolean): string | null {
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
  if (width * height > 8_388_608 || width > 16384 || height > 16384) return null;
  const mask = new Uint8Array(width * height);
  const tracks = new Map<number, { phase: number; values: Map<number, number> }>();
  function hair(distance: number, across: number) {
    const track = Math.floor(across);
    let row = tracks.get(track);
    if (!row) {
      row = { phase: noise(track, -(2 ** 40)), values: new Map() };
      tracks.set(track, row);
    }
    const at = distance / 40 + row.phase,
      cell = Math.floor(at);
    let a = row.values.get(cell),
      b = row.values.get(cell + 1);
    if (a === undefined) row.values.set(cell, (a = noise(track, cell)));
    if (b === undefined) row.values.set(cell + 1, (b = noise(track, cell + 1)));
    return a + (b - a) * smooth(at - cell);
  }
  let distance = 0,
    work = 0;
  for (let i = 1; i <= points.length; i++) {
    const dot = i === points.length;
    if (dot && distance > 0) break;
    const j = dot ? 0 : i - 1,
      k = dot ? 0 : i;
    const a = points[j],
      b = points[k],
      dx = b.x - a.x,
      dy = b.y - a.y;
    const len = Math.hypot(dx, dy);
    if (!dot && !len) continue;
    const ux = len ? dx / len : 1,
      uy = len ? dy / len : 0;
    const ra = widths[j] / 2,
      rb = widths[k] / 2,
      radius = Math.max(ra, rb);
    const x0 = Math.ceil(Math.min(a.x, b.x) - radius - 0.5),
      x1 = Math.floor(Math.max(a.x, b.x) + radius - 0.5);
    const y0 = Math.ceil(Math.min(a.y, b.y) - radius - 0.5),
      y1 = Math.floor(Math.max(a.y, b.y) + radius - 0.5);
    work += (x1 - x0 + 1) * (y1 - y0 + 1);
    if (work > 8_388_608) return null;
    for (let y = y0; y <= y1; y++) {
      for (let x = x0; x <= x1; x++) {
        const index = (y - top) * width + x - left;
        if (mask[index]) continue;
        const cx = x + 0.5 - a.x,
          cy = y + 0.5 - a.y,
          along = cx * ux + cy * uy;
        const t = len ? Math.min(1, Math.max(0, along / len)) : 0;
        const r = ra + (rb - ra) * t;
        if ((cx - t * dx) ** 2 + (cy - t * dy) ** 2 > r * r) continue;
        const pressure = (a.pressure + (b.pressure - a.pressure) * t) / (modern ? 255 : 1);
        const speed = (a.speed + (b.speed - a.speed) * t) * (modern ? 1 : 4);
        const coverage = (0.55 + 0.45 * smooth(pressure / 0.5)) * (1 - 0.15 * smooth((speed - 24) / 136));
        if (coverage >= 1 || hair(distance + along, ux * cy - uy * cx) < coverage) mask[index] = 1;
      }
    }
    distance += len;
  }
  // Encode inked scanline runs as rectangles. Both SVG and PDF can clip
  // against these runs without rasterizing the page or decoding an image per pen stroke.
  const runs: string[] = [];
  for (let y = 0; y < height; y++) {
    for (let x = 0; x < width;) {
      if (!mask[y * width + x]) {
        x++;
        continue;
      }
      const start = x++;
      while (x < width && mask[y * width + x]) x++;
      const w = x - start;
      if (runs.length >= 120_000) return null;
      runs.push('M' + (left + start) + ' ' + (top + y) + 'h' + w + 'v1h-' + w + 'z');
    }
  }
  return runs.join('');
}
