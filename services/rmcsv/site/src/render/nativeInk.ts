import { parse, renderToSvg, type RmItem, type RmPage, type RmStroke } from 'remarkable-rm';
import { imageMarker, prepareNative, type Capture } from './nativeFormat';

export interface NativeArtwork {
  drawing: string;
  width: number;
  height: number;
  hasMarks: boolean;
  warnings: string[];
  images: string[];
  backgroundVisible: boolean;
  documentVisible: boolean;
}
const pointScale = 72 / 226;
const maxPoints = 240_000;
const maxCharacters = 16_000_000;

function imageElement(image: Capture, index: number, asset: number) {
  const [first, second, , fourth] = image.vertices;
  const du = second.u - first.u,
    dv = second.v - first.v,
    eu = fourth.u - first.u,
    ev = fourth.v - first.v;
  const determinant = du * ev - eu * dv;
  if (Math.abs(determinant) < 1e-8) return '';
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
  const poly = image.vertices.map((p) => p.x + ',' + p.y).join(' ');
  return `<clipPath id="crop-${index}"><polygon points="${poly}"/></clipPath><g clip-path="url(#crop-${index})"><use href="#asset-${asset}" transform="matrix(${[a, b, c, d, tx, ty].join(' ')})"/></g>`;
}

// Screen coordinates in the toolkit's SVG are expressed in 72-dpi print points.
// Keep native placement in tablet coordinates, including capture UV coordinates.
function toolkitPage(page: RmPage) {
  const svg = renderToSvg({ version: 6, pages: [page] });
  const start = svg.indexOf('>', svg.indexOf('<svg ')) + 1;
  const inner = svg.slice(start, svg.lastIndexOf('</svg>'));
  // Convert generated, fixed-format inline styles into SVG presentation attributes.
  // Blob images obey the same CSP as the reader. No document text is used as markup.
  return (
    '<g transform="scale(' +
    1 / pointScale +
    ')">' +
    inner
      .replace(
        /<polyline style="fill:none; stroke:(rgb\([\d,]+\)); stroke-width:([\d.-]+); opacity:([\d.eE+-]+)(?:; mix-blend-mode:multiply)?"/g,
        '<polyline fill="none" stroke="$1" stroke-width="$2" opacity="$3"',
      )
      .replace('class="root-text" style="display:inline"', 'class="root-text"') +
    '</g>'
  );
}

export function nativeArtwork(
  bytes: Uint8Array,
  requestedWidth?: number,
  requestedHeight?: number,
): NativeArtwork {
  if (bytes.length > 8 * 1024 * 1024) throw Error('The native page exceeds the rendering limit.');
  const format = prepareNative(bytes);
  const doc = parse(format.input);
  const page = doc.pages[0];
  if (doc.pages.length !== 1) throw Error('Unexpected native page count.');
  const width = format.width ?? requestedWidth ?? 1404;
  let height = format.height ?? requestedHeight ?? 1872;
  if (
    !Number.isFinite(width) ||
    !Number.isFinite(height) ||
    width < 1 ||
    height < 1 ||
    width > 32_768 ||
    height > 131_072
  )
    throw Error('Unsupported native page dimensions.');
  const anchors =
    '_anchorPositions' in page && page._anchorPositions instanceof Map ? page._anchorPositions : null;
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
  const visible = (y: number) => {
    if (!Number.isFinite(y) || Math.abs(y) > 131_072)
      throw Error('The native page exceeds the page size limit.');
    height = Math.max(height, Math.ceil(y));
  };
  function renderItems(items: RmItem[], anchorY: number, depth: number): string {
    if (depth > 64) throw Error('The native page has too many nested groups.');
    const result: string[] = [];
    let strokes: RmStroke[] = [];
    let enclosed = 0;
    function flush() {
      if (!strokes.length) return;
      result.push(
        content(
          toolkitPage({ layers: [{ id: 'ink', visible: true, items: strokes }] }).replace(
            '<g id="ink">',
            '<g>',
          ),
        ),
      );
      strokes = [];
    }
    for (const item of items) {
      if (++objects > 32_000) throw Error('The native page contains too many objects.');
      if (item.type === 'stroke') {
        points += item.points.length;
        if (points > maxPoints) throw Error('The native page contains too many points.');
        if (!item.points.length) continue;
        for (const p of item.points) {
          if (!Number.isFinite(p.x) || Math.abs(p.x) > 131_072 || !Number.isFinite(p.width))
            throw Error('Invalid native pen data.');
          visible(p.y + anchorY);
        }
        if (item.pen === 'eraser' || item.pen === 'eraser-area') {
          flush();
          if (!result.length) continue;
          if (defs.length >= 180) throw Error('The native page contains too many erase regions.');
          const id = 'erase-' + defs.length;
          const path = item.points.map((p) => p.x + ',' + p.y).join(' ');
          const thick = Math.max(1, item.points[0].width / (doc.version === 6 ? 4 : 1), item.thicknessScale);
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
          if (item.points.length === 1) {
            // A single SVG polyline vertex has no visible stroke.
            const p = item.points[0],
              colour = item.colour;
            flush();
            result.push(
              `<circle cx="${p.x}" cy="${p.y}" r="${Math.max(0.45, p.width / (doc.version === 6 ? 8 : 2))}" fill="rgb(${colour.r},${colour.g},${colour.b})"/>`,
            );
          } else strokes.push(item);
        }
        continue;
      }
      flush();
      if (item.type === 'group') {
        const x = item.anchorId ? (item.anchorOriginX ?? 0) : 0;
        const y = Number(anchors?.get(item.anchorId) ?? 0);
        result.push(
          `<g transform="translate(${x} ${y})">`,
          renderItems(item.items, anchorY + y, depth + 1),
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
          for (const p of picture.vertices) visible(p.y + anchorY);
          result.push(content(imageElement(picture, index, n)));
          hasMarks = true;
          continue;
        }
        const { r, g, b } = item.colour;
        for (const rect of item.rectangles) {
          if (
            ![rect.x, rect.y, rect.width, rect.height].every(
              (n) => Number.isFinite(n) && Math.abs(n) <= 131_072,
            )
          )
            throw Error('Invalid highlight placement.');
          if (rect.width <= 0 || rect.height <= 0) continue;
          hasMarks = true;
          visible(rect.y + rect.height + anchorY);
          result.push(
            content(
              `<rect x="${rect.x}" y="${rect.y}" width="${rect.width}" height="${rect.height}" fill="rgb(${r},${g},${b})" fill-opacity=".4"/>`,
            ),
          );
        }
      }
    }
    flush();
    if (enclosed > 128) throw Error('The native page contains too many nested masks.');
    return result.join('');
  }
  const drawing = page.layers.filter((l) => l.visible).map((l) => renderItems(l.items, 0, 0));
  if (
    page.rootText?.paragraphs.some(
      (p) => p.spans.some((s) => s.text.trim()) || p.style.startsWith('checkbox'),
    )
  ) {
    hasMarks = true;
    drawing.push(content(toolkitPage({ layers: [], rootText: page.rootText })));
    // Read the actual drawn text baselines so scrolling text is retained.
    for (const match of drawing[drawing.length - 1].matchAll(/<text x="[^"]*" y="([-\d.]+)"/g))
      visible(Number(match[1]) / pointScale + 32);
  }
  return {
    drawing: `<defs>${defs.join('')}</defs><g transform="translate(${doc.version === 6 ? width / 2 : 0} 0)">${drawing.join('')}</g>`,
    width,
    height,
    hasMarks,
    warnings: [...format.warnings],
    images,
    backgroundVisible: format.backgroundVisible,
    documentVisible: format.documentVisible,
  };
}
