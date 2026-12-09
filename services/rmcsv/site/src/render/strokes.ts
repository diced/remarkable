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
    if (stroke.pen === 'marker') width *= 0.74;
    if (stroke.pen === 'mechanical-pencil' || stroke.pen === 'pencil') width *= 0.69;
    if (stroke.pen === 'paintbrush') width *= 0.72 * opening(point.pressure / 255);
  }
  return Math.min(200, Math.max(0.7, width));
}
const coord = (v: number) => Math.round(v * 100) / 100;
const pair = (x: number, y: number) => coord(x) + ' ' + coord(y);

// Extend each side of the recorded centreline by its local nib radius. The
// bisector joins consecutive samples without holes or overlaps at width changes.
export function strokeSVG(stroke: RmStroke, modern: boolean) {
  const { points, pen, penColour, colour } = stroke;
  const widths = points.map((p) => penWidth(stroke, p, modern));
  let ink = palette[penColour] ?? '#000000';
  const marker = pen === 'highlighter' || pen === 'shader';
  if (marker) {
    if (['highlight', 'yellow', 'yellow-2'].includes(penColour)) ink = '#fefd60';
    if (['green', 'green-2'].includes(penColour)) ink = '#a9fa5c';
    if (penColour === 'pink') ink = '#ff55cf';
    if (penColour === 'grey-overlap') ink = '#000000';
  }
  if (colour.a !== undefined) ink = 'rgb(' + [colour.r, colour.g, colour.b].join(',') + ')';
  const alpha = colour.a
    ? colour.a / 255
    : pen === 'shader' || (marker && penColour === 'grey-overlap')
      ? 0.251
      : 1;
  const opacity =
    (alpha === 1 ? '' : ' opacity="' + coord(alpha) + '"') + (marker ? ' style="mix-blend-mode:darken"' : '');
  const first = points[0],
    radius = widths[0] / 2;
  if (points.every((p) => p.x === first.x && p.y === first.y)) {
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
    return (
      '<polyline fill="none" stroke="' +
      ink +
      '" stroke-width="' +
      coord(width) +
      '" stroke-linecap="' +
      (pen === 'highlighter' ? 'butt' : 'round') +
      '" stroke-linejoin="' +
      (pen === 'highlighter' ? 'miter' : 'round') +
      '" points="' +
      points.map((p) => pair(p.x, p.y)).join(' ') +
      '"' +
      opacity +
      '/>'
    );
  }
  const left: string[] = [],
    right: string[] = [];
  let nx = 0,
    ny = 0;
  for (let i = 0; i < points.length; i++) {
    const p = points[i],
      next = points[i + 1];
    let ax = nx,
      ay = ny;
    if (next) {
      const dx = next.x - p.x,
        dy = next.y - p.y,
        length = Math.hypot(dx, dy);
      if (!length) continue;
      nx = -dy / length;
      ny = dx / length;
    }
    if (!left.length) {
      ax = nx;
      ay = ny;
    }
    const r = widths[i] / 2,
      m = Math.max(1 + nx * ax + ny * ay, 0.5);
    const x = ((ax + nx) * r) / m,
      y = ((ay + ny) * r) / m;
    left.push(pair(p.x + x, p.y + y));
    right.push(pair(p.x - x, p.y - y));
  }
  const last = points[points.length - 1],
    lastR = widths[widths.length - 1] / 2;
  // Filled outlines stay vector paths in both the viewer and the PDF export.
  const outline = 'M ' + left.join(' L ') + ' L ' + right.reverse().join(' L ') + ' Z';
  const tip = (p: RmPoint, r: number) =>
    '<circle cx="' +
    coord(p.x) +
    '" cy="' +
    coord(p.y) +
    '" r="' +
    coord(r) +
    '" fill="' +
    ink +
    '"' +
    opacity +
    '/>';
  return (
    '<path d="' + outline + '" fill="' + ink + '"' + opacity + '/>' + tip(first, radius) + tip(last, lastR)
  );
}
