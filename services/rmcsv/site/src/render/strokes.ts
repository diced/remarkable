import type { RmPoint, RmStroke } from 'remarkable-rm';

export const palette = {
  black: '#000000',
  grey: '#909090',
  white: '#ffffff',
  yellow: '#fade29',
  green: '#29b859',
  pink: '#f270b3',
  blue: '#304ae0',
  red: '#c23132',
  'grey-overlap': '#808080',
  highlight: '#fade29',
  'green-2': '#91da71',
  cyan: '#74d2e8',
  magenta: '#c07fd2',
  'yellow-2': '#fae719',
  'highlighter-blue': '#beeafe',
  'highlighter-orange': '#ffc38c',
  'highlighter-grey': '#c7c7c6',
};
const brushOpening = [
  [0.19, 0],
  [0.22, 0.23],
  [0.28, 0.45],
  [0.34, 0.68],
  [0.41, 0.9],
  [0.47, 1],
];
function opening(pressure: number) {
  if (pressure <= brushOpening[0][0]) return 0;
  for (let i = 1; i < brushOpening.length; i++) {
    const [end, size] = brushOpening[i],
      [start, previous] = brushOpening[i - 1];
    if (pressure < end) return previous + ((size - previous) * (pressure - start)) / (end - start);
  }
  return 1;
}
export function penWidth(stroke: RmStroke, point: RmPoint, modern: boolean) {
  let width = point.width / (modern ? 4 : 1);
  if (modern) {
    if (stroke.toolId === 16) width *= 0.74;
    if (stroke.toolId === 13 || stroke.toolId === 14) width *= 0.69;
    if (stroke.toolId === 12) width *= 0.72 * opening(point.pressure / 255);
  }
  return Math.min(200, Math.max(0.7, width));
}
// Rust formats ink at two decimals with ties to even. A mean of two
// quarter-unit samples often lands exactly halfway, e.g. 3.625 → 3.62.
function coord(value: number) {
  const scaled = value * 100;
  const nearest = Math.round(scaled);
  if (nearest - scaled !== 0.5) return nearest / 100;
  // Only eighths are exact binary midpoints between hundredths. Scaling
  // can hide which side other samples were on, so format those directly.
  if (!Number.isInteger(value * 8)) return Number(value.toFixed(2));
  return (nearest % 2 === 0 ? nearest : nearest - 1) / 100;
}
const pair = (x: number, y: number) => coord(x) + ' ' + coord(y);

// Simplify only where the centreline and its changing width still agree with the pen samples.
function straightRun(points: RmPoint[], widths: number[] | undefined, start: number, end: number) {
  const a = points[start],
    b = points[end],
    dx = b.x - a.x,
    dy = b.y - a.y;
  const lengthSquared = dx * dx + dy * dy;
  if (lengthSquared < 1e-8) return false;
  for (let i = start + 1; i < end; i++) {
    const x = points[i].x - a.x,
      y = points[i].y - a.y;
    // A sample beyond either end is a pen reversal, even on a perfectly straight line.
    const t = (x * dx + y * dy) / lengthSquared;
    const cross = dx * y - dy * x;
    if (t < 0 || t > 1 || cross * cross > 0.01 * lengthSquared) return false;
    if (widths && Math.abs(widths[i] - (widths[start] + t * (widths[end] - widths[start]))) > 0.25)
      return false;
  }
  return true;
}

// As in the desktop renderer, join each pair of samples with a tapered
// strip and round both ends. Every subpath winds the same way so overlaps
// and pen reversals keep their ink. The eraser uses the same geometry.
export function penSegment(
  ax: number,
  ay: number,
  bx: number,
  by: number,
  ra: number,
  rb: number,
  start = true,
  end = true,
) {
  const dx = bx - ax,
    dy = by - ay;
  const square = dx * dx + dy * dy;
  if (square < 1e-12) return '';
  const inv = 1 / Math.sqrt(square);
  const ux = dx * inv,
    uy = dy * inv;
  // Two quarter-circle cubics from the left edge to the right via the tip.
  function cap(x: number, y: number, r: number) {
    const u = ux * r,
      v = uy * r,
      k = 0.5522847498307936;
    return [
      pair(x - v, y + u),
      'C',
      pair(x - v + k * u, y + u + k * v),
      pair(x + u - k * v, y + v + k * u),
      pair(x + u, y + v),
      'C',
      pair(x + u + k * v, y + v - k * u),
      pair(x + v + k * u, y - u + k * v),
      pair(x + v, y - u),
    ].join(' ');
  }
  const first = pair(ax - uy * ra, ay + ux * ra);
  const tip = end
    ? cap(bx, by, rb)
    : pair(bx - uy * rb, by + ux * rb) + ' L ' + pair(bx + uy * rb, by - ux * rb);
  const base = start ? cap(ax, ay, -ra) : pair(ax + uy * ra, ay - ux * ra);
  return 'M ' + first + ' L ' + tip + ' L ' + base + ' Z';
}

// At gentle joins the next strip already covers each rounded end except
// for a small outer arc. Keep complete caps at reversals, short segments
// and rapid pressure changes. Limit omitted overlap to 0.05 units.
function join(points: RmPoint[], widths: number[], i: number, j: number, k: number) {
  const { x, y } = points[j],
    r = widths[j] / 2;
  const dx = x - points[i].x,
    dy = y - points[i].y;
  const ex = points[k].x - x,
    ey = points[k].y - y;
  const a = Math.sqrt(dx * dx + dy * dy),
    b = Math.sqrt(ex * ex + ey * ey);
  if (a < r || b < r) return;
  const slope = Math.max(0, (r - widths[i] / 2) / a, (r - widths[k] / 2) / b);
  if (r * slope * slope > 0.1) return;
  const dot = (dx * ex + dy * ey) / (a * b);
  if (dot < 0) return;
  const left = dx * ey - dy * ex < 0;
  const u = (left ? -dy / a : ey / b) * r,
    v = (left ? dx / a : -ex / b) * r;
  const w = (left ? -ey / b : dy / a) * r,
    z = (left ? ex / b : -dx / a) * r;
  const start = pair(x + u, y + v),
    end = pair(x + w, y + z);
  if (start === end) return '';
  const prefix = 'M ' + pair(x, y) + ' L ' + start;
  if (r * (1 - Math.sqrt((1 + dot) / 2)) < 0.05) return prefix + ' L ' + end + ' Z';
  const bend = (4 / 3) * Math.tan(Math.acos(dot) / 4);
  return (
    prefix +
    ' C ' +
    pair(x + u + bend * v, y + v - bend * u) +
    ' ' +
    pair(x + w - bend * z, y + z + bend * w) +
    ' ' +
    end +
    ' Z'
  );
}

function samples(points: RmPoint[], widths?: number[]) {
  const indices = [0];
  let start = 0;
  while (start < points.length - 1) {
    let end = start + 1;
    while (end + 1 < points.length && end - start < 24 && straightRun(points, widths, start, end + 1)) end++;
    indices.push(end);
    start = end;
  }
  return indices;
}

// Freehand erasers have a constant width. Collapse nearly straight runs
// with the same 0.1-unit tolerance as ink to bound inverse clip work.
export function eraserPath(points: RmPoint[]) {
  return samples(points)
    .map((i) => points[i].x + ',' + points[i].y)
    .join(' ');
}

function linePath(points: RmPoint[], widths: number[], uniform: boolean) {
  const indices = samples(points, widths);
  if (uniform) return indices.map((i) => pair(points[i].x, points[i].y)).join(' ');
  let cap = true;
  const parts: string[] = [];
  for (let i = 1; i < indices.length; i++) {
    const from = indices[i - 1],
      to = indices[i];
    const a = points[from],
      b = points[to];
    const seam = i + 1 < indices.length ? join(points, widths, from, to, indices[i + 1]) : undefined;
    const piece = penSegment(a.x, a.y, b.x, b.y, widths[from] / 2, widths[to] / 2, cap, seam === undefined);
    if (piece) parts.push(piece);
    if (seam) parts.push(seam);
    cap = seam === undefined;
  }
  return parts.join(' ');
}

export function strokeSVG(stroke: RmStroke, widths: number[]) {
  const { points, pen, penColour, colour } = stroke;
  let ink = palette[penColour] ?? '#000000';
  const marker = pen === 'highlighter' || pen === 'shader';
  if (marker) {
    if (['highlight', 'yellow', 'yellow-2'].includes(penColour)) ink = '#fefd60';
    if (['green', 'green-2'].includes(penColour)) ink = '#a9fa5c';
    if (penColour === 'pink') ink = '#ff55cf';
    if (penColour === 'grey-overlap') ink = '#000000';
  }
  if (colour.a !== undefined) ink = 'rgb(' + [colour.r, colour.g, colour.b].join(',') + ')';
  // Darken blends each marker with the artwork below it. Only the shader
  // and overlap-grey marker have implicit transparency on the tablet.
  const alpha = colour.a
    ? colour.a / 255
    : pen === 'shader' || (marker && penColour === 'grey-overlap')
      ? 0.251
      : 1;
  const opacity =
    (alpha === 1 ? '' : ' opacity="' + alpha + '"') + (marker ? ' style="mix-blend-mode:darken"' : '');
  const first = points[0],
    radius = widths[0] / 2;
  if (points.every((p) => p.x === first.x && p.y === first.y)) {
    if (pen === 'highlighter') {
      return `<rect x="${coord(first.x - radius)}" y="${coord(first.y - radius)}" width="${coord(2 * radius)}" height="${coord(2 * radius)}" fill="${ink}"${opacity}/>`;
    }
    return (
      '<circle cx="' +
      coord(first.x) +
      '" cy="' +
      coord(first.y) +
      '" r="' +
      coord(radius) +
      '" fill="' +
      ink +
      '"' +
      opacity +
      '/>'
    );
  }
  if (pen === 'fineliner' || pen === 'highlighter' || widths.every((w) => Math.abs(w - widths[0]) < 0.15)) {
    const width = widths.reduce((a, b) => a + b, 0) / widths.length;
    const joins =
      pen === 'highlighter'
        ? 'stroke-linecap="butt" stroke-linejoin="miter" stroke-miterlimit="2"'
        : 'stroke-linecap="round" stroke-linejoin="round"';
    const line = linePath(points, widths, true);
    return `<polyline fill="none" stroke="${ink}" stroke-width="${coord(width)}" ${joins} points="${line}"${opacity}/>`;
  }
  return '<path d="' + linePath(points, widths, false) + '" fill="' + ink + '"' + opacity + '/>';
}
