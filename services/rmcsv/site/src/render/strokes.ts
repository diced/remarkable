import type { RmPoint, RmStroke } from 'remarkable-rm';

const palette = {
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
const coord = (v: number) => Math.round(v * 100) / 100;
const pair = (x: number, y: number) => coord(x) + ' ' + coord(y);

// Simplify only where the centreline and its changing width still agree with the pen samples.
function straightRun(points: RmPoint[], widths: number[], start: number, end: number) {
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
    if (Math.abs(widths[i] - (widths[start] + t * (widths[end] - widths[start]))) > 0.25) return false;
  }
  return true;
}

// Build a union of tapered strips and outside arcs. A pen reversing direction
// over its own marks must add ink, including at the tight turns inside small letters.
function outline(points: RmPoint[], widths: number[]) {
  const parts: string[] = [];
  const polygon = (vertices: string[]) => parts.push('M ' + vertices.join(' L ') + ' Z');
  function arc(p: RmPoint, r: number, angle: number, sweep: number, cap = false) {
    const step = r <= 0.1 ? Math.PI : 2 * Math.acos(1 - 0.1 / r);
    const count = Math.min(64, Math.max(cap ? 2 : 1, Math.ceil(Math.abs(sweep) / step)));
    const vertices: string[] = [];
    for (let k = 0; k <= count; k++) {
      const a = angle + (sweep * k) / count;
      vertices.push(pair(p.x + r * Math.cos(a), p.y + r * Math.sin(a)));
    }
    if (sweep > 0) vertices.reverse();
    if (!cap) vertices.unshift(pair(p.x, p.y));
    polygon(vertices);
  }
  let start = 0,
    firstAngle: number | undefined,
    prevAngle: number | undefined;
  while (start < points.length - 1) {
    let end = start + 1;
    while (end + 1 < points.length && end - start < 24 && straightRun(points, widths, start, end + 1)) end++;
    const a = points[start],
      b = points[end];
    const dx = b.x - a.x,
      dy = b.y - a.y,
      len = Math.hypot(dx, dy);
    if (len) {
      const nx = -dy / len,
        ny = dx / len,
        r = widths[start] / 2,
        s = widths[end] / 2;
      polygon([
        pair(a.x + nx * r, a.y + ny * r),
        pair(b.x + nx * s, b.y + ny * s),
        pair(b.x - nx * s, b.y - ny * s),
        pair(a.x - nx * r, a.y - ny * r),
      ]);
      const direction = Math.atan2(dy, dx);
      if (prevAngle !== undefined) {
        const turn = Math.atan2(Math.sin(direction - prevAngle), Math.cos(direction - prevAngle));
        if (Math.abs(turn) > 1e-6) arc(a, r, prevAngle + (turn < 0 ? Math.PI / 2 : -Math.PI / 2), turn);
      }
      firstAngle ??= direction;
      prevAngle = direction;
    }
    start = end;
  }
  if (firstAngle !== undefined && prevAngle !== undefined) {
    arc(points[0], widths[0] / 2, firstAngle - Math.PI / 2, -Math.PI, true);
    arc(points.at(-1)!, widths.at(-1)! / 2, prevAngle + Math.PI / 2, -Math.PI, true);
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
  // Some SVG renderers ignore CSS darken, especially on transparent overlays.
  // Keep the marker translucent there as well as in composited exports.
  const alpha = Math.min(
    colour.a ? colour.a / 255 : 1,
    pen === 'shader' || (marker && penColour === 'grey-overlap') ? 0.251 : marker ? 0.4 : 1,
  );
  const opacity =
    (alpha === 1 ? '' : ' opacity="' + coord(alpha) + '"') + (marker ? ' style="mix-blend-mode:darken"' : '');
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
    const line = points.map((p) => pair(p.x, p.y)).join(' ');
    return `<polyline fill="none" stroke="${ink}" stroke-width="${coord(width)}" ${joins} points="${line}"${opacity}/>`;
  }
  return '<path d="' + outline(points, widths) + '" fill="' + ink + '"' + opacity + '/>';
}
