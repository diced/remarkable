import {
  concatTransformationMatrix,
  drawObject,
  numberToString,
  popGraphicsState,
  pushGraphicsState,
  StandardFonts,
  setGraphicsState,
  type PDFFont,
  PDFName,
  PDFStream,
  type PDFImage,
  type PDFPage,
  type PDFDocument,
  type PDFRef,
} from 'pdf-lib';
import { penSegment } from '../render/strokes';
import { shapes, type Shape } from './shapes';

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
  fonts: Record<string, PDFRef>;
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
// Generated paths already use decimal numbers in PDF syntax. Validate a
// whole operator at a time rather than allocating and formatting a number
// for every control point. Handle exponent notation from custom templates.
const decimal = '-?\\d{1,7}(?:\\.\\d+)?';
const pathCommand = new RegExp(`(?:([ML])((?: ${decimal}){2})|C((?: ${decimal}){6})|Z)(?: |$)`, 'y');
function templatePath(raw: string) {
  const text = /[eE]/.test(raw)
    ? raw.replace(/-?\d+(?:\.\d+)?[eE][+-]?\d+/g, (v) => numberToString(number(v)))
    : raw;
  pathCommand.lastIndex = 0;
  const output: string[] = [];
  while (pathCommand.lastIndex < text.length) {
    const part = pathCommand.exec(text);
    if (!part) throw unsupported;
    output.push(part[1] ? part[2] + (part[1] === 'M' ? ' m' : ' l') : part[3] ? part[3] + ' c' : ' h');
  }
  return output.join('');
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

const attributes = {
  svg: 'xmlns width height viewBox',
  g: 'clip-path mask',
  text: 'xml:space x y font-size font-family font-weight text-anchor',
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
  'style fill stroke stroke-width fill-opacity opacity stroke-opacity stroke-linejoin stroke-linecap stroke-miterlimit stroke-dasharray';
const groups = new Set(['svg', 'g', 'defs']);
// Each page can have thousands of strokes, all using the same attributes.
const allowed = new Map(
  Object.entries(attributes).map(([kind, names]) => [
    kind,
    new Set(('id transform ' + names + (groups.has(kind) ? '' : ' ' + common)).trim().split(/\s+/)),
  ]),
);

function simplePolygon(p: number[]) {
  let end = p.length;
  if (p[end - 2] === p[0] && p[end - 1] === p[1]) end -= 2;
  function side(a: number, b: number, c: number) {
    return (p[b] - p[a]) * (p[c + 1] - p[a + 1]) - (p[b + 1] - p[a + 1]) * (p[c] - p[a]);
  }
  for (let a = 0; a < end; a += 2) {
    const b = (a + 2) % end;
    for (let c = a + 4; c < end; c += 2) {
      const d = (c + 2) % end;
      if (d === a) continue;
      if (
        Math.max(p[a], p[b]) < Math.min(p[c], p[d]) ||
        Math.max(p[c], p[d]) < Math.min(p[a], p[b]) ||
        Math.max(p[a + 1], p[b + 1]) < Math.min(p[c + 1], p[d + 1]) ||
        Math.max(p[c + 1], p[d + 1]) < Math.min(p[a + 1], p[b + 1])
      )
        continue;
      if (side(a, b, c) * side(a, b, d) <= 0 && side(c, d, a) * side(c, d, b) <= 0) return false;
    }
  }
  return true;
}

// A native eraser removes earlier siblings and leaves later strokes alone.
// Clip separately for every segment so retracing a cut cannot put ink back.
// This avoids painting white over the underlying PDF, template or other layers.
function eraserClip(mask: Shape, budget: { remaining: number }) {
  const [box, cut] = mask.children;
  if (
    mask.childElementCount !== 2 ||
    mask.getAttribute('maskUnits') !== 'userSpaceOnUse' ||
    box.localName !== 'rect' ||
    box.getAttribute('fill') !== 'white' ||
    cut.childElementCount !== 0
  )
    throw unsupported;
  const bounds = ['x', 'y', 'width', 'height'].map((key) => number(box.getAttribute(key)));
  const outside = operands(bounds) + ' re\n';
  function subtract(shape: string) {
    if (--budget.remaining < 0) throw unsupported;
    return outside + shape + ' W* n';
  }
  const n = (key: string) => number(cut.getAttribute(key));
  if (cut.localName === 'circle' && cut.getAttribute('fill') === 'black')
    return subtract(circle(n('cx'), n('cy'), n('r')));
  const points = args(cut.getAttribute('points') ?? '');
  if (points.length % 2 || points.length < 4) throw unsupported;
  if (cut.localName === 'polygon' && cut.getAttribute('fill') === 'black') {
    // W* is the complement of a simple polygon, but a re-traced area can
    // have nonzero winding even when its crossing count is even. Let the
    // compositor handle self-intersections. Bound segment pairs per sheet.
    if (points.length / 2 > budget.remaining) throw unsupported;
    budget.remaining -= points.length / 2 - 1;
    if (!simplePolygon(points)) throw unsupported;
    const path: string[] = [];
    for (let i = 0; i < points.length; i += 2)
      path.push(operands([points[i], points[i + 1]]) + (i ? ' l' : ' m'));
    return subtract(path.join(' ') + ' h');
  }
  if (
    cut.localName !== 'polyline' ||
    cut.getAttribute('stroke') !== 'black' ||
    cut.getAttribute('stroke-linecap') !== 'round' ||
    cut.getAttribute('stroke-linejoin') !== 'round'
  )
    throw unsupported;
  const radius = n('stroke-width') / 2;
  if (radius <= 0 || points.length > (budget.remaining + 1) * 2) throw unsupported;
  const commands: string[] = [];
  for (let i = 2; i < points.length; i += 2) {
    const segment = penSegment(points[i - 2], points[i - 1], points[i], points[i + 1], radius, radius);
    if (segment) commands.push(subtract(templatePath(segment)));
  }
  return commands.join('\n');
}

// Use the PDF standard faces for representable notebook text and stock
// labels. Respect the layout engine's measured word positions and widths.
// Fallback is per layer when a glyph has no standard WinAnsi encoding.
type FontLookup = (name: StandardFonts) => PDFFont;
// PDF base fonts do not kern automatically. Use the same per-pair advances
// for layout and painting, otherwise a wide pair can run into the next word.
const advances = new WeakMap<PDFFont, Map<string, number>>();
function baseFontRun(font: PDFFont, input: string, size: number) {
  const hex = font.encodeText(input).asString();
  // pdf-lib encodes Ÿ correctly but measures it as lowercase ÿ. Use the
  // matching uppercase Y advance in all eight base faces for layout only.
  const text = input.includes('Ÿ') ? input.replaceAll('Ÿ', 'Y') : input;
  if (hex.length !== text.length * 2) throw unsupported;
  let widths = advances.get(font);
  if (!widths) advances.set(font, (widths = new Map()));
  const measure = (s: string) => {
    let width = widths.get(s);
    if (width === undefined) {
      width = font.widthOfTextAtSize(s, 1000);
      // Keep common pairs without retaining every distinct pair from a
      // long document. Single glyphs are limited to a base font's 256 codes.
      if (s.length === 1 || widths.size < 2048) widths.set(s, width);
    }
    return width;
  };
  const pieces: string[] = [];
  let start = 0,
    previous = measure(text[0]),
    total = previous;
  for (let i = 1; i < text.length; i++) {
    const next = measure(text[i]);
    const adjust = previous + next - measure(text.slice(i - 1, i + 1));
    if (adjust) {
      pieces.push('<' + hex.slice(2 * start, 2 * i) + '>', String(adjust));
      start = i;
    }
    total += next - adjust;
    previous = next;
  }
  const last = '<' + hex.slice(2 * start) + '>';
  const show = pieces.length ? '[' + pieces.join(' ') + ' ' + last + '] TJ' : last + ' Tj';
  return { show, width: (total * size) / 1000 };
}

function textOperators(el: Shape, lookup: FontLookup, used: Form['fonts']) {
  const size = number(el.getAttribute('font-size')),
    baseline = number(el.getAttribute('y'));
  const serif = el.getAttribute('font-family') === 'NotebookSerif';
  const faces = serif
    ? [
        StandardFonts.TimesRoman,
        StandardFonts.TimesRomanBold,
        StandardFonts.TimesRomanItalic,
        StandardFonts.TimesRomanBoldItalic,
      ]
    : [
        StandardFonts.Helvetica,
        StandardFonts.HelveticaBold,
        StandardFonts.HelveticaOblique,
        StandardFonts.HelveticaBoldOblique,
      ];
  const output: string[] = [];
  const runs = el.childElementCount ? el.children : [el];
  for (const span of runs) {
    if (span !== el && (span.localName !== 'tspan' || span.childElementCount)) throw unsupported;
    const raw = span.textContent ?? '';
    const text = el.getAttribute('xml:space') === 'preserve' ? raw : raw.replace(/[ \t\r\n]+/g, ' ').trim();
    if (!text) continue;
    const bold = number(span.getAttribute('font-weight'), 400) >= 600;
    const italic = span.getAttribute('font-style') === 'italic';
    const name = faces[Number(bold) + 2 * Number(italic)];
    const font = lookup(name);
    used[name] = font.ref;
    let run;
    try {
      run = baseFontRun(font, text, size);
    } catch {
      throw unsupported;
    }
    const { show, width } = run;
    const advance = number(span.getAttribute('textLength'), width);
    if (!(width > 0 && advance >= 0)) throw unsupported;
    const x = number(span.getAttribute('x')) - (el.getAttribute('text-anchor') === 'end' ? advance : 0);
    // The form flips the y axis for the SVG coordinate system. Make the
    // glyphs upright again at the original baseline.
    output.push(
      'BT /' +
        name +
        ' ' +
        numberToString(size) +
        ' Tf ' +
        operands([advance / width, 0, 0, -1, x, baseline]) +
        ' Tm ' +
        show +
        ' ET',
    );
    if (span.getAttribute('text-decoration') === 'line-through')
      output.push(operands([x, baseline - 0.3 * size, advance, size / 20]) + ' re f');
  }
  return output.join('\n');
}

export function vectorArtwork(svg: string, lookup?: FontLookup): Form | null {
  if (
    svg.length > 32_000_000 ||
    (svg.length > 16_000_000 &&
      svg.replace(/data:image\/(?:jpeg|png|webp);base64,[\w+/=]+/g, '').length > 16_000_000)
  )
    return null;
  try {
    // The preview puts letters such as Š in a separate font span. Keep the
    // whole word together for kerning and let the PDF font check WinAnsi.
    if (svg.includes('<style>'))
      svg = svg
        .replace(/<style>[^<]*<\/style>/g, '')
        .replace(/<tspan font-family="Notebook-latin-ext">([^<]+)<\/tspan>/g, '$1');
    const fonts: Form['fonts'] = {};
    const root = shapes(svg);
    if (root?.localName !== 'svg') return null;
    const [x, y, width, height] = args(root.getAttribute('viewBox') ?? '');
    if (x !== 0 || y !== 0 || !(width > 0 && height > 0)) return null;
    const lines = ['1 0 0 -1 0 ' + numberToString(height) + ' cm'];
    const opacity = new Map<string, { CA: number; ca: number; BM?: string }>(),
      states = new Map<string, string>();
    const images = new Map<string, string>(),
      clips = new Map<string, string>();
    // Bound accumulated PDF clipping work for unusually long freehand erases.
    const eraseBudget = { remaining: 1024 };
    let count = 0;
    function visit(el: Shape, depth: number) {
      const kind = el.localName;
      const attrs = allowed.get(kind);
      if (!attrs || depth > 80 || ++count > 16000) throw unsupported;
      const group = groups.has(kind);
      for (const attribute of el.attrs.keys()) if (!attrs.has(attribute)) throw unsupported;
      const attr = (key: string) => el.getAttribute(key),
        num = (key: string, defaultValue?: number) => number(attr(key), defaultValue);
      lines.push('q');
      if (attr('transform')) lines.push(transform(attr('transform')!));
      if (kind === 'text') {
        if (!lookup || el.childElementCount > 16_000) throw unsupported;
        lines.push(textOperators(el, lookup, fonts));
      } else if (kind === 'clipPath') {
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
        if (kind === 'g' && attr('mask')) {
          const id = /^url\(#(erase-\d+)\)$/.exec(attr('mask')!)?.[1];
          if (!id || !clips.has(id)) throw unsupported;
          lines.push(clips.get(id)!);
        }
        if (kind === 'g' && attr('clip-path')) {
          const id = /^url\(#((?:crop|ballpoint)-\d+)\)$/.exec(attr('clip-path')!)?.[1];
          if (!id || !clips.has(id)) throw unsupported;
          lines.push(clips.get(id)!);
        }
        if (kind === 'defs') {
          for (const image of el.children) {
            const id = image.getAttribute('id'),
              url = image.getAttribute('href');
            if (image.localName === 'mask' && id && /^erase-\d+$/.test(id) && !clips.has(id)) {
              clips.set(id, eraserClip(image, eraseBudget));
              continue;
            }
            if (
              image.localName !== 'image' ||
              !id ||
              !/^asset-\d+$/.test(id) ||
              images.has(id) ||
              !url ||
              !/^data:image\/(?:png|jpeg|webp);base64,/.test(url) ||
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
        if (outline && attr('stroke-dasharray')) {
          const dash = args(attr('stroke-dasharray')!);
          if (dash.length > 256 || dash.some((n) => n <= 0)) throw unsupported;
          lines.push('[' + operands(dash) + '] 0 d');
        }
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
    return { width, height, stream, opacity, images, fonts };
  } catch (error) {
    if (error === unsupported) return null;
    throw error;
  }
}

// pdf-lib otherwise retains the decoded pixels of every PNG until save().
// Embed each one immediately and count compressed streams, including alpha.
async function commitImage(image: PDFImage) {
  await image.embed();
  const stream = image.doc.context.lookup(image.ref, PDFStream);
  const alpha = stream.dict.lookupMaybe(PDFName.of('SMask'), PDFStream);
  return stream.getContentsSize() + (alpha?.getContentsSize() ?? 0);
}

export interface PDFLayer {
  width: number;
  height: number;
  ref: PDFRef;
  bytes: number;
  crop?: [number, number, number, number, number, number];
}

// The canvas already holds RGBA samples. Embed those directly as an RGB
// image with an optional soft mask. This avoids a PNG encode/decode cycle
// and lets a few words on a large transparent page stay a small image.
export function embedRaster(
  { context }: PDFDocument,
  image: ImageData,
  deflate?: (data: Uint8Array) => Uint8Array,
): PDFLayer {
  const { width, height, data } = image;
  let left = width,
    right = 0,
    top = height,
    bottom = 0;
  let opaque = true;
  for (let y = 0; y < height; y++) {
    const start = y * width;
    for (let x = 0; x < width; x++) {
      const a = data[(start + x) * 4 + 3];
      if (a !== 255) opaque = false;
      if (!a) continue;
      if (x < left) left = x;
      if (x >= right) right = x + 1;
      if (y < top) top = y;
      bottom = y + 1;
    }
  }
  if (!bottom) {
    left = top = 0;
    right = bottom = 1;
  }
  const w = right - left,
    h = bottom - top;
  const rgb = new Uint8Array(w * h * 3),
    alpha = opaque ? undefined : new Uint8Array(w * h);
  for (let y = top, i = 0; y < bottom; y++) {
    for (let x = left, src = 4 * (y * width + left); x < right; x++, src += 4, i++) {
      rgb[i * 3] = data[src];
      rgb[i * 3 + 1] = data[src + 1];
      rgb[i * 3 + 2] = data[src + 2];
      if (alpha) alpha[i] = data[src + 3];
    }
  }
  let bytes = 0;
  function embed(input: Uint8Array, color: string, mask?: PDFRef) {
    const dict = {
      Type: 'XObject',
      Subtype: 'Image',
      Width: w,
      Height: h,
      ColorSpace: color,
      BitsPerComponent: 8,
      SMask: mask,
    };
    const stream = deflate
      ? context.stream(deflate(input), { ...dict, Filter: 'FlateDecode' })
      : context.flateStream(input, dict);
    bytes += stream.getContentsSize();
    return context.register(stream);
  }
  const ref = embed(rgb, 'DeviceRGB', alpha && embed(alpha, 'DeviceGray'));
  return {
    ref,
    bytes,
    width: 1,
    height: 1,
    crop: [w / width, 0, 0, h / height, left / width, 1 - bottom / height],
  };
}

export async function embedVector(
  doc: PDFDocument,
  form: Form,
  signal: AbortSignal,
  webp: (url: string, signal: AbortSignal) => Promise<Uint8Array>,
  deflate?: (stream: string) => Uint8Array,
): Promise<PDFLayer | null> {
  const { context } = doc;
  const images: Record<string, PDFRef> = {};
  let bytes = 0;
  for (const [name, url] of form.images) {
    signal.throwIfAborted();
    try {
      const image = url.startsWith('data:image/jpeg;')
        ? await doc.embedJpg(url)
        : await doc.embedPng(url.startsWith('data:image/webp;') ? await webp(url, signal) : url);
      bytes += await commitImage(image);
      images[name] = image.ref;
    } catch {
      signal.throwIfAborted();
      return null;
    }
  }
  const graphics = Object.fromEntries([...form.opacity].map(([key, value]) => [key, context.obj(value)]));
  const dict = {
    Type: 'XObject',
    Subtype: 'Form',
    BBox: [0, 0, form.width, form.height],
    Resources: { ExtGState: graphics, XObject: images, Font: form.fonts },
  };
  const obj = deflate
    ? context.stream(deflate(form.stream), { ...dict, Filter: 'FlateDecode' })
    : context.flateStream(form.stream, dict);
  return {
    width: form.width,
    height: form.height,
    ref: context.register(obj),
    bytes: bytes + obj.getContentsSize(),
  };
}

export function drawLayer(page: PDFPage, form: PDFLayer, placement: Placement, darken = false) {
  const name = page.node.newXObject('Artwork', form.ref);
  const angle = ((placement.rotate?.angle ?? 0) * Math.PI) / 180,
    c = Math.round(Math.cos(angle)),
    s = Math.round(Math.sin(angle));
  const w = placement.width / form.width,
    h = placement.height / form.height;
  const blend = darken
    ? page.node.newExtGState('Highlight', page.doc.context.obj({ Type: 'ExtGState', BM: 'Darken' }))
    : null;
  page.pushOperators(
    pushGraphicsState(),
    ...(blend ? [setGraphicsState(blend)] : []),
    concatTransformationMatrix(c * w, s * w, -s * h, c * h, placement.x, placement.y),
    ...(form.crop ? [concatTransformationMatrix(...form.crop)] : []),
    drawObject(name),
    popGraphicsState(),
  );
}
