import {
  concatTransformationMatrix,
  drawObject,
  numberToString,
  popGraphicsState,
  pushGraphicsState,
  type PDFPage,
  type PDFDocument,
  type PDFRef,
} from 'pdf-lib';

interface Placement {
  x: number;
  y: number;
  width: number;
  height: number;
  rotate?: { angle: number };
}
type Form = {
  width: number;
  height: number;
  stream: string;
  images: Map<string, string>;
  size: number;
  opacity: Map<string, { CA: number; ca: number; BM?: string }>;
};
const unsupported = new Error('Requires compositing');
function number(raw: string | null, fallback?: number) {
  if (raw === null && fallback !== undefined) return fallback;
  if (!raw || !raw.trim()) throw unsupported;
  const n = Number(raw);
  if (!Number.isFinite(n) || Math.abs(n) > 10_000_000) throw unsupported;
  return n;
}
function args(text: string) {
  return text
    .trim()
    .split(/[\s,]+/)
    .map((value) => number(value));
}
function operands(values: number[]) {
  return values.map(numberToString).join(' ');
}
function paint(raw: string) {
  if (raw === 'none' || raw === 'transparent') return '';
  if (raw === 'white' || raw === 'black') return raw === 'white' ? '1 1 1' : '0 0 0';
  const hex = /^#([\da-f]{3}|[\da-f]{6})$/i.exec(raw);
  const rgb = /^rgb\(([\d,\s]+)\)$/.exec(raw);
  let channels: number[];
  if (hex) {
    const value = hex[1].length === 3 ? [...hex[1]].map((x) => x + x).join('') : hex[1];
    channels = [0, 2, 4].map((i) => parseInt(value.slice(i, i + 2), 16));
  } else if (rgb) channels = args(rgb[1]);
  else throw unsupported;
  if (channels.length !== 3 || channels.some((n) => n < 0 || n > 255)) throw unsupported;
  return operands(channels.map((n) => n / 255));
}
function transform(raw: string) {
  const m = /^(scale|translate|matrix)\(([^)]+)\)$/.exec(raw);
  if (!m) throw unsupported;
  const a = args(m[2]);
  if (m[1] === 'matrix' && a.length === 6) return operands(a) + ' cm';
  if (a.length < 1 || a.length > 2 || m[1] === 'matrix') throw unsupported;
  return (
    operands(m[1] === 'scale' ? [a[0], 0, 0, a[1] ?? a[0], 0, 0] : [1, 0, 0, 1, a[0], a[1] ?? 0]) + ' cm'
  );
}
function templatePath(raw: string) {
  const tokens = raw.trim().split(/[\s,]+/),
    output: string[] = [];
  for (let i = 0; i < tokens.length;) {
    const cmd = tokens[i++],
      n = cmd === 'M' || cmd === 'L' ? 2 : cmd === 'C' ? 6 : cmd === 'Z' ? 0 : -1;
    if (n < 0 || i + n > tokens.length) throw unsupported;
    output.push(
      operands(tokens.slice(i, i + n).map((t) => number(t))) + ' ' + (cmd === 'Z' ? 'h' : cmd.toLowerCase()),
    );
    i += n;
  }
  return output.join('\n');
}
function circle(x: number, y: number, r: number) {
  if (r < 0) throw unsupported;
  const k = r * 0.5522847498307936;
  return [
    operands([x + r, y]) + ' m',
    operands([x + r, y + k, x + k, y + r, x, y + r]) + ' c',
    operands([x - k, y + r, x - r, y + k, x - r, y]) + ' c',
    operands([x - r, y - k, x - k, y - r, x, y - r]) + ' c',
    operands([x + k, y - r, x + r, y - k, x + r, y]) + ' c h',
  ].join('\n');
}

// The worker emits horizontal one-unit ink runs for the ballpoint stencil.
function ballpointClip(path: string) {
  const run = /M(-?\d+) (-?\d+)h(\d+)v1h-(\d+)z/y;
  const commands: string[] = [];
  while (run.lastIndex < path.length) {
    const match = run.exec(path);
    if (!match || match[3] !== match[4]) throw unsupported;
    commands.push(operands(match.slice(1, 4).map((v) => number(v))) + ' 1 re');
  }
  return commands.join('\n') + ' W n';
}

const shapes: Record<string, string> = {
  svg: 'xmlns width height viewBox',
  g: 'clip-path',
  use: 'href',
  clipPath: '',
  defs: '',
  path: 'd',
  rect: 'x y width height',
  circle: 'cx cy r',
  polyline: 'points',
  polygon: 'points',
};
const common =
  'style fill stroke stroke-width fill-opacity opacity stroke-opacity stroke-linejoin stroke-linecap stroke-miterlimit';
// Only convert the finite, generated drawing vocabulary we understand. Masks,
// text and unfamiliar SVG features use the composited canvas as a whole.
export interface ArtworkElement {
  readonly localName: string;
  readonly firstElementChild: ArtworkElement | null;
  readonly childElementCount: number;
  readonly children: Iterable<ArtworkElement>;
  getAttribute(key: string): string | null;
  getAttributeNames(): string[];
}
export function vectorArtwork(svg: string, parse?: (svg: string) => ArtworkElement | null): Form | null {
  if (
    svg.length > 32_000_000 ||
    (svg.length > 16_000_000 &&
      svg.replace(/data:image\/(?:jpeg|png);base64,[\w+/=]+/g, '').length > 16_000_000)
  )
    return null;
  try {
    const root = parse ? parse(svg) : new DOMParser().parseFromString(svg, 'image/svg+xml').documentElement;
    if (root?.localName !== 'svg') return null;
    const [x, y, width, height] = args(root.getAttribute('viewBox') ?? '');
    if (x !== 0 || y !== 0 || !(width > 0 && height > 0)) return null;
    const lines = ['1 0 0 -1 0 ' + numberToString(height) + ' cm'];
    const opacity = new Map<string, { CA: number; ca: number; BM?: string }>(),
      states = new Map<string, string>();
    const images = new Map<string, string>(),
      clips = new Map<string, string>();
    let count = 0;
    function visit(el: ArtworkElement, depth: number) {
      const kind = el.localName;
      if (!Object.hasOwn(shapes, kind) || depth > 80 || ++count > 16000) throw unsupported;
      const group = kind === 'svg' || kind === 'g' || kind === 'defs';
      const attrs = new Set(
        ('id transform ' + shapes[kind] + ' ' + (group ? '' : common)).trim().split(/\s+/),
      );
      for (const attribute of el.getAttributeNames()) if (!attrs.has(attribute)) throw unsupported;
      const attr = (key: string) => el.getAttribute(key),
        num = (key: string, defaultValue?: number) => number(attr(key), defaultValue);
      lines.push('q');
      if (attr('transform')) lines.push(transform(attr('transform')!));
      if (kind === 'clipPath') {
        const id = attr('id'),
          poly = el.firstElementChild;
        if (!id || el.childElementCount !== 1 || !poly) throw unsupported;
        if (/^ballpoint-\d+$/.test(id) && poly.localName === 'path') {
          clips.set(id, ballpointClip(poly.getAttribute('d') ?? ''));
        } else if (/^crop-\d+$/.test(id) && poly.localName === 'polygon') {
          const points = args(poly.getAttribute('points') ?? '');
          if (points.length !== 8) throw unsupported;
          const path = [0, 2, 4, 6]
            .map((i) => operands(points.slice(i, i + 2)) + (i ? ' l' : ' m'))
            .join(' ');
          clips.set(id, path + ' h W n');
        } else throw unsupported;
      } else if (kind === 'use') {
        const id = attr('href')?.slice(1);
        if (!id || !images.has(id)) throw unsupported;
        // PDF images have their first row at the top of a y-up unit square.
        lines.push('1 0 0 -1 0 1 cm /' + id + ' Do');
      } else if (group) {
        if (kind === 'g' && attr('clip-path')) {
          const id = /^url\(#((?:crop|ballpoint)-\d+)\)$/.exec(attr('clip-path')!)?.[1];
          if (!id || !clips.has(id)) throw unsupported;
          lines.push(clips.get(id)!);
        }
        if (kind === 'defs') {
          for (const image of el.children) {
            const id = image.getAttribute('id'),
              url = image.getAttribute('href');
            if (
              image.localName !== 'image' ||
              !id ||
              !/^asset-\d+$/.test(id) ||
              images.has(id) ||
              !url ||
              !/^data:image\/(?:png|jpeg);base64,/.test(url) ||
              image.getAttribute('width') !== '1' ||
              image.getAttribute('height') !== '1' ||
              image.getAttribute('preserveAspectRatio') !== 'none'
            )
              throw unsupported;
            images.set(id, url);
          }
        }
        if (kind === 'svg' && el !== root) {
          const view = args(attr('viewBox') ?? '');
          if (
            view.length !== 4 ||
            view[0] !== 0 ||
            view[1] !== 0 ||
            view[2] !== num('width') ||
            view[3] !== num('height')
          )
            throw unsupported;
          lines.push('0 0 ' + operands(view.slice(2)) + ' re W n');
        }
        if (kind !== 'defs') for (const child of el.children) visit(child, depth + 1);
      } else {
        const fill = paint(attr('fill') ?? 'black'),
          stroke = paint(attr('stroke') ?? 'none');
        const fillOpacity = num('fill-opacity', 1) * num('opacity', 1),
          strokeOpacity = num('stroke-opacity', 1) * num('opacity', 1);
        if (fillOpacity < 0 || fillOpacity > 1 || strokeOpacity < 0 || strokeOpacity > 1) throw unsupported;
        const style = attr('style');
        if (style && style !== 'mix-blend-mode:darken') throw unsupported;
        if (style || fillOpacity !== 1 || strokeOpacity !== 1) {
          const key = fillOpacity + '/' + strokeOpacity + '/' + (style ?? '');
          let name = states.get(key);
          if (!name) {
            if (states.size >= 512) throw unsupported;
            name = 'G' + states.size;
            states.set(key, name);
            opacity.set(name, { CA: strokeOpacity, ca: fillOpacity, ...(style ? { BM: 'Darken' } : {}) });
          }
          lines.push('/' + name + ' gs');
        }
        const lineWidth = num('stroke-width', 1);
        if (lineWidth < 0) throw unsupported;
        const cap = ['butt', 'round', 'square'].indexOf(attr('stroke-linecap') ?? 'butt');
        const join = ['miter', 'round', 'bevel'].indexOf(attr('stroke-linejoin') ?? 'miter');
        if (cap < 0 || join < 0) throw unsupported;
        if (fill) lines.push(fill + ' rg');
        const outline = stroke && lineWidth > 0;
        if (outline)
          lines.push(
            stroke +
              ' RG ' +
              numberToString(lineWidth) +
              ' w ' +
              cap +
              ' J ' +
              join +
              ' j ' +
              numberToString(num('stroke-miterlimit', 4)) +
              ' M',
          );
        if (kind === 'path') lines.push(templatePath(attr('d') ?? ''));
        else if (kind === 'rect') {
          const w = attr('width') === '100%' ? width : num('width'),
            h = attr('height') === '100%' ? height : num('height');
          lines.push(operands([num('x', 0), num('y', 0), w, h]) + ' re');
        } else if (kind === 'circle') lines.push(circle(num('cx', 0), num('cy', 0), num('r')));
        else {
          const points = args(attr('points') ?? '');
          if (points.length % 2 || points.length < 2) throw unsupported;
          for (let i = 0; i < points.length; i += 2)
            lines.push(operands([points[i], points[i + 1]]) + (i ? ' l' : ' m'));
          if (kind === 'polygon') lines.push('h');
        }
        lines.push(fill ? (outline ? 'B' : 'f') : outline ? 'S' : 'n');
      }
      lines.push('Q');
    }
    visit(root, 0);
    const stream = lines.join('\n');
    const size = stream.length + [...images.values()].reduce((n, v) => n + v.length, 0);
    return { width, height, stream, opacity, images, size };
  } catch (error) {
    if (error === unsupported) return null;
    throw error;
  }
}

export async function embedArtworkImages(doc: PDFDocument, images: Form['images'], signal: AbortSignal) {
  const resources: Record<string, PDFRef> = {};
  for (const [name, url] of images) {
    signal.throwIfAborted();
    try {
      const image = url.startsWith('data:image/jpeg;') ? await doc.embedJpg(url) : await doc.embedPng(url);
      resources[name] = image.ref;
    } catch {
      return null;
    }
  }
  return resources;
}

export function drawVectorPage(
  page: PDFPage,
  form: Form,
  placement: Placement,
  images: Record<string, PDFRef>,
) {
  const { context } = page.doc;
  const graphics = Object.fromEntries([...form.opacity].map(([key, value]) => [key, context.obj(value)]));
  const obj = context.flateStream(form.stream, {
    Type: 'XObject',
    Subtype: 'Form',
    BBox: [0, 0, form.width, form.height],
    Resources: { ExtGState: graphics, XObject: images },
  });
  const name = page.node.newXObject('Artwork', context.register(obj));
  const angle = ((placement.rotate?.angle ?? 0) * Math.PI) / 180,
    c = Math.round(Math.cos(angle)),
    s = Math.round(Math.sin(angle));
  const w = placement.width / form.width,
    h = placement.height / form.height;
  page.pushOperators(
    pushGraphicsState(),
    concatTransformationMatrix(c * w, s * w, -s * h, c * h, placement.x, placement.y),
    drawObject(name),
    popGraphicsState(),
  );
}
