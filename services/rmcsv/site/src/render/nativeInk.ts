import { parse, type RmItem, type RmStroke } from 'remarkable-rm';
import { imageMarker, prepareNative, type Capture } from './nativeFormat';
import { ballpointMask } from './ballpoint';
import { eraserPath, palette, penWidth, strokeSVG } from './strokes';

export interface NativeArtwork {
  offsetX: number;
  offsetY: number;
  drawing: string;
  typed?: string;
  width: number;
  height: number;
  baseHeight: number;
  hasMarks: boolean;
  warnings: string[];
  retryable: boolean;
  images: string[];
  backgroundVisible: boolean;
  documentVisible: boolean;
}
const maxPoints = 240_000;
const maxCharacters = 16_000_000;
const pointsPerUnit = 0.317180616;

export interface NativeImage {
  name: string;
  vertices: Capture['vertices'];
  matrix: [number, number, number, number, number, number];
  x: number;
  y: number;
}

function imageMatrix(image: Capture): NativeImage['matrix'] | undefined {
  const [first, second, , fourth] = image.vertices;
  const du = second.u - first.u,
    dv = second.v - first.v,
    eu = fourth.u - first.u,
    ev = fourth.v - first.v;
  const determinant = du * ev - eu * dv;
  if (Math.abs(determinant) < 1e-8) return;
  const dx = second.x - first.x,
    dy = second.y - first.y,
    ex = fourth.x - first.x,
    ey = fourth.y - first.y;
  const a = (dx * ev - ex * dv) / determinant,
    b = (dy * ev - ey * dv) / determinant;
  const c = (ex * du - dx * eu) / determinant,
    d = (ey * du - dy * eu) / determinant;
  const tx = first.x - first.u * a - first.v * c,
    ty = first.y - first.u * b - first.v * d;
  return [a, b, c, d, tx, ty];
}
function imageElement(image: Capture, index: number, asset: number, matrix: NativeImage['matrix']) {
  const poly = image.vertices.map((p) => p.x + ',' + p.y).join(' ');
  return `<clipPath id="crop-${index}"><polygon points="${poly}"/></clipPath><g clip-path="url(#crop-${index})"><use href="#asset-${asset}" transform="matrix(${matrix.join(' ')})"/></g>`;
}

// v3/v5 recorded coordinates on the upright 1404 × 1872 screen. Match the
// native reader's f32 frame, then convert PDF points back to paper units.
function legacyFrame(width: number, height: number, source: boolean, landscape: boolean) {
  const f32 = Math.fround;
  const fit = Math.min(
    f32((landscape ? 1872 : 1404) / f32(width * pointsPerUnit)),
    f32((landscape ? 1404 : 1872) / f32(height * pointsPerUnit)),
  );
  const scale = source ? f32(1 / fit) : 1;
  const units = source ? 1 / pointsPerUnit : 1;
  const length = (v: number) => f32(v * scale) * units;
  function coordinate(value: number, limit: number) {
    const v = length(value);
    // A rounding error at the paper edge must not add a five-millimetre margin.
    return Math.abs(v - limit) < 0.01 ? limit : v;
  }
  return (stroke: RmStroke) => {
    stroke.thicknessScale = length(stroke.thicknessScale);
    for (const p of stroke.points) {
      const { x, y } = p;
      p.x = coordinate(landscape ? y : x, width);
      p.y = coordinate(landscape ? f32(1404 - x) : y, height);
      p.width = length(p.width);
    }
  };
}

export async function nativeArtwork(
  bytes: Uint8Array,
  requestedWidth?: number,
  requestedHeight?: number,
  sourcePage = false,
  landscape = false,
): Promise<NativeArtwork> {
  if (bytes.length > 8 * 1024 * 1024) throw Error('The native page exceeds the rendering limit.');
  const format = prepareNative(bytes);
  const doc = parse(format.input);
  const page = doc.pages[0];
  if (doc.pages.length !== 1) throw Error('Unexpected native page count.');
  const width = (sourcePage ? requestedWidth : format.width) ?? requestedWidth ?? (landscape ? 1872 : 1404);
  const height =
    (sourcePage ? requestedHeight : format.height) ?? requestedHeight ?? (landscape ? 1404 : 1872);
  if (
    !Number.isFinite(width) ||
    !Number.isFinite(height) ||
    width < 1 ||
    height < 1 ||
    width > 32_768 ||
    height > 131_072
  )
    throw Error('Unsupported native page dimensions.');
  const rawAnchors =
    '_anchorPositions' in page && page._anchorPositions instanceof Map
      ? page._anchorPositions
      : new Map<string, number>();
  const requested = new Set<string>();
  const collect = (items: RmItem[], depth: number) => {
    if (depth > 64) throw Error('The native page has too many nested groups.');
    for (const item of items)
      if (item.type === 'group') {
        if (item.anchorId) requested.add(item.anchorId);
        collect(item.items, depth + 1);
      }
  };
  const hasText = page.rootText?.paragraphs.some(
    (p) => p.spans.some((s) => s.text.trim()) || p.style.startsWith('checkbox'),
  );
  let text: Awaited<ReturnType<(typeof import('./notebookText'))['layoutText']>> | undefined;
  if (page.rootText && (hasText || rawAnchors.size)) {
    for (const layer of page.layers) if (layer.visible) collect(layer.items, 0);
    const { layoutText } = await import('./notebookText');
    text = await layoutText(page.rootText, rawAnchors, requested);
  }
  const images: string[] = [],
    defs: string[] = [];
  const textureBudget = { remaining: 64 << 20 };
  let points = 0,
    objects = 0,
    chars = 0,
    hasMarks = false;
  const content = (s: string) => {
    chars += s.length;
    if (chars > maxCharacters) throw Error('The native artwork exceeds the rendering limit.');
    return s;
  };
  const modern = doc.version === 6;
  const place = modern ? null : legacyFrame(width, height, sourcePage, landscape);
  const center = modern ? width / 2 : 0;
  let left = 0,
    top = 0,
    right = width,
    bottom = height,
    deepest = 0;
  const coordinate = (v: number) => Number.isFinite(v) && Math.abs(v) <= 131_072;
  function visible(x: number, y: number, radius = 0) {
    if (!coordinate(x) || !coordinate(y)) throw Error('Invalid artwork position.');
    x += center;
    const r = sourcePage ? 0 : radius;
    if (x < 0) left = Math.min(left, x - r);
    if (x > width) right = Math.max(right, x + r);
    if (y < 0) top = Math.min(top, y - r);
    bottom = Math.max(bottom, y + r);
    deepest = Math.max(deepest, y);
  }
  function renderItems(items: RmItem[], anchorX: number, anchorY: number, depth: number): string {
    if (depth > 64) throw Error('The native page has too many nested groups.');
    const result: string[] = [];
    let enclosed = 0;
    for (const item of items) {
      if (++objects > 32_000) throw Error('The native page contains too many objects.');
      if (item.type === 'stroke') {
        points += item.points.length;
        if (points > maxPoints) throw Error('The native page contains too many points.');
        if (!item.points.length) continue;
        place?.(item);
        const erasing = item.pen === 'eraser' || item.pen === 'eraser-area';
        const widths: number[] | null = erasing ? null : [];
        for (const p of item.points) {
          if (!coordinate(p.x) || !coordinate(p.y) || !Number.isFinite(p.width))
            throw Error('Invalid native pen data.');
          if (widths) {
            const width = penWidth(item, p, modern);
            widths.push(width);
            visible(p.x + anchorX, p.y + anchorY, width / 2);
          }
        }
        if (!widths) {
          if (!result.length) continue;
          if (defs.length >= 180) throw Error('The native page contains too many erase regions.');
          const id = 'erase-' + defs.length;
          const path =
            item.pen === 'eraser-area'
              ? item.points.map((p) => p.x + ',' + p.y).join(' ')
              : eraserPath(item.points);
          const first = item.points[0];
          const thick = Math.max(1, penWidth(item, first, modern), item.thicknessScale);
          if (!Number.isFinite(thick) || thick > 262144) throw Error('Invalid eraser width.');
          const erase = item.points.every((p) => p.x === first.x && p.y === first.y)
            ? `<circle cx="${first.x}" cy="${first.y}" r="${thick / 2}" fill="black"/>`
            : item.pen === 'eraser-area'
              ? `<polygon fill="black" points="${path}"/>`
              : `<polyline fill="none" stroke="black" stroke-width="${thick}" stroke-linecap="round" stroke-linejoin="round" points="${path}"/>`;
          defs.push(
            content(
              `<mask id="${id}" maskUnits="userSpaceOnUse" x="-131072" y="-131072" width="262144" height="262144"><rect x="-131072" y="-131072" width="262144" height="262144" fill="white"/>${erase}</mask>`,
            ),
          );
          result.unshift(`<g mask="url(#${id})">`);
          result.push('</g>');
          enclosed++;
        } else {
          hasMarks = true;
          const stroke = strokeSVG(item, widths);
          if (
            item.toolId === 15 &&
            item.points.some((p) => p.x !== item.points[0].x || p.y !== item.points[0].y)
          ) {
            const mask = ballpointMask(item.points, widths, modern, textureBudget);
            if (mask !== null) {
              if (mask) {
                const id = 'ballpoint-' + objects;
                result.push(
                  content(
                    `<clipPath id="${id}"><path d="${mask}"/></clipPath><g clip-path="url(#${id})">${stroke}</g>`,
                  ),
                );
              }
              continue;
            }
            format.warnings.add('A large ballpoint stroke is shown without its ink texture.');
          }
          result.push(content(stroke));
        }
        continue;
      }
      if (item.type === 'group') {
        const anchor = item.anchorId ? text?.anchors.get(item.anchorId) : undefined;
        const x = item.anchorId ? (item.anchorOriginX ?? anchor?.x ?? 0) : 0;
        const y = anchor?.y ?? 0;
        result.push(
          `<g transform="translate(${x} ${y})">`,
          renderItems(item.items, anchorX + x, anchorY + y, depth + 1),
          '</g>',
        );
      } else if (item.type === 'highlight') {
        if (item.text.startsWith(imageMarker) && !item.rectangles.length) {
          const index = Number(item.text.slice(imageMarker.length));
          const picture = format.captures[index];
          const name = picture && format.names.get(picture.key);
          if (!name) {
            format.warnings.add('A captured image is unavailable.');
            continue;
          }
          let n = images.indexOf(name);
          if (n < 0) n = images.push(name) - 1;
          for (const p of picture.vertices) visible(p.x + anchorX, p.y + anchorY);
          const matrix = imageMatrix(picture);
          if (matrix) result.push(content(imageElement(picture, index, n, matrix)));
          hasMarks = true;
          continue;
        }
        // Glyph ranges use ordinary palette colors with fixed 40% opacity.
        // A custom AARRGGBB value replaces just the three color channels.
        const { r, g, b, a } = item.colour;
        const fill = a === undefined && item.penColour ? palette[item.penColour] : `rgb(${r},${g},${b})`;
        for (const rect of item.rectangles) {
          if (![rect.x, rect.y, rect.width, rect.height].every(coordinate))
            throw Error('Invalid highlight placement.');
          if (rect.width <= 0 || rect.height <= 0) continue;
          hasMarks = true;
          visible(rect.x + anchorX, rect.y + anchorY);
          visible(rect.x + rect.width + anchorX, rect.y + rect.height + anchorY);
          result.push(
            content(
              `<rect x="${rect.x}" y="${rect.y}" width="${rect.width}" height="${rect.height}" fill="${fill}" fill-opacity="0.4"/>`,
            ),
          );
        }
      }
    }
    if (enclosed > 128) throw Error('The native page contains too many nested masks.');
    return result.join('');
  }
  const drawing = page.layers.filter((l) => l.visible).map((l) => renderItems(l.items, 0, 0, 0));
  if (hasText && text) {
    hasMarks = true;
    for (const warning of text.warnings) format.warnings.add(warning);
    content(text.drawing);
    visible(0, text.bottom);
  }
  if (sourcePage) {
    const margin = (5 * 72) / 25.4 / pointsPerUnit;
    if (left < 0) left -= margin;
    if (top < 0) top -= margin;
    if (right > width) right += margin;
    if (bottom > height) bottom += margin;
  } else {
    if (left < 0 || right > width) {
      // Extend to at least landscape width, keeping the paper centered even
      // when an ink stroke or captured image extends beyond both orientations.
      const extra = Math.max((height - width) / 2, -left, right - width);
      left = -extra;
      right = width + extra;
    }
    bottom = deepest > height + 47 ? bottom + 47 : height;
  }
  const origin = '<g transform="translate(' + (center - left) + ' ' + -top + ')">';
  return {
    drawing: '<defs>' + defs.join('') + '</defs>' + origin + drawing.join('') + '</g>',
    typed: hasText && text ? origin + text.drawing + '</g>' : undefined,
    width: right - left,
    height: bottom - top,
    baseHeight: height,
    offsetX: -left,
    offsetY: -top,
    hasMarks,
    warnings: [...format.warnings],
    retryable: text?.retryable ?? false,
    images,
    backgroundVisible: format.backgroundVisible,
    documentVisible: format.documentVisible,
  };
}
