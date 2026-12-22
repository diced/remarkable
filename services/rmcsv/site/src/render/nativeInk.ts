import { parse, type RmItem } from 'remarkable-rm';
import { imageMarker, prepareNative, type Capture } from './nativeFormat';
import { ballpointMask } from './ballpoint';
import { penWidth, strokeSVG } from './strokes';

export interface NativeArtwork {
  offsetX: number;
  offsetY: number;
  drawing: string;
  width: number;
  height: number;
  hasMarks: boolean;
  warnings: string[];
  images: string[];
  backgroundVisible: boolean;
  documentVisible: boolean;
}
const maxPoints = 240_000;
const maxCharacters = 16_000_000;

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

export async function nativeArtwork(
  bytes: Uint8Array,
  requestedWidth?: number,
  requestedHeight?: number,
  sourcePage = false,
  drawImage?: (image: NativeImage) => void,
): Promise<NativeArtwork> {
  if (bytes.length > 8 * 1024 * 1024) throw Error('The native page exceeds the rendering limit.');
  const format = prepareNative(bytes);
  const doc = parse(format.input);
  const page = doc.pages[0];
  if (doc.pages.length !== 1) throw Error('Unexpected native page count.');
  const width = (sourcePage ? requestedWidth : format.width) ?? requestedWidth ?? 1404;
  const height = (sourcePage ? requestedHeight : format.height) ?? requestedHeight ?? 1872;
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
          const path = item.points.map((p) => p.x + ',' + p.y).join(' ');
          const thick = Math.max(1, item.points[0].width / (modern ? 4 : 1), item.thicknessScale);
          const erase =
            item.pen === 'eraser-area'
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
          if (item.toolId === 15 && item.points.length > 1) {
            const mask = ballpointMask(item.points, widths, modern);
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
          if (matrix) {
            if (drawImage) {
              drawImage({ name, vertices: picture.vertices, matrix, x: center + anchorX, y: anchorY });
              result.push('<g/>'); // Keep following erasers in the scene.
            } else result.push(content(imageElement(picture, index, n, matrix)));
          }
          hasMarks = true;
          continue;
        }
        const { r, g, b } = item.colour;
        for (const rect of item.rectangles) {
          if (![rect.x, rect.y, rect.width, rect.height].every(coordinate))
            throw Error('Invalid highlight placement.');
          if (rect.width <= 0 || rect.height <= 0) continue;
          hasMarks = true;
          visible(rect.x + anchorX, rect.y + anchorY);
          visible(rect.x + rect.width + anchorX, rect.y + rect.height + anchorY);
          result.push(
            content(
              `<rect x="${rect.x}" y="${rect.y}" width="${rect.width}" height="${rect.height}" fill="rgb(${r},${g},${b})" fill-opacity=".4" style="mix-blend-mode:darken"/>`,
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
    drawing.unshift(content(text.drawing));
    visible(0, text.bottom);
  }
  if (sourcePage) {
    const margin = (5 * 72) / 25.4 / 0.317180616;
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
  return {
    drawing:
      '<defs>' +
      defs.join('') +
      '</defs><g transform="translate(' +
      (center - left) +
      ' ' +
      -top +
      ')">' +
      drawing.join('') +
      '</g>',
    width: right - left,
    height: bottom - top,
    offsetX: -left,
    offsetY: -top,
    hasMarks,
    warnings: [...format.warnings],
    images,
    backgroundVisible: format.backgroundVisible,
    documentVisible: format.documentVisible,
  };
}
