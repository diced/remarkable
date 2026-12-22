import { isRecord } from '../protocol/types';

type Variables = Map<string, number>;
const invalid = () => Error('This page template uses an unsupported or oversized drawing.');
const precedence = new Map(
  Object.entries({
    '||': 1,
    '&&': 2,
    '==': 3,
    '!=': 3,
    '===': 3,
    '!==': 3,
    '<': 4,
    '<=': 4,
    '>': 4,
    '>=': 4,
    '+': 5,
    '-': 5,
    '*': 6,
    '/': 6,
    '%': 6,
  }),
);
function combine(op: string, a: number, b: number): number {
  switch (op) {
    case '+':
      return a + b;
    case '-':
      return a - b;
    case '*':
      return a * b;
    case '/':
      return a / b;
    case '%':
      return a % b;
    case '<':
      return Number(a < b);
    case '<=':
      return Number(a <= b);
    case '>':
      return Number(a > b);
    case '>=':
      return Number(a >= b);
    case '==':
    case '===':
      return Number(a === b);
    case '!=':
    case '!==':
      return Number(a !== b);
    case '&&':
      return a && b;
    case '||':
      return a || b;
    default:
      throw invalid();
  }
}
function bounded(value: number) {
  if (!Number.isFinite(value) || Math.abs(value) > 1e7) throw invalid();
  return value;
}

function evaluate(raw: unknown, env: Variables): number {
  if (typeof raw === 'number' || typeof raw === 'boolean') return bounded(Number(raw));
  if (typeof raw !== 'string' || raw.length > 512) throw invalid();
  if (env.has(raw)) return env.get(raw)!;
  const tokens =
    raw.match(
      /(?:\d+(?:\.\d*)?|\.\d+)(?:[eE][+-]?\d+)?|[\p{L}_$][\p{L}\p{N}_$]*|<=|>=|===?|!==?|&&|\|\||[()!%+*/<>?:-]/gu,
    ) ?? [];
  if (tokens.join('') !== raw.replace(/\s/g, '') || tokens.length > 128) throw invalid();
  let i = 0;
  function term(level: number): number {
    const token = tokens[i++];
    let a: number;
    if (token === '(') {
      a = term(0);
      if (tokens[i++] !== ')') throw invalid();
    } else if (token === '-') a = -term(7);
    else if (token === '+') a = term(7);
    else if (token === '!') a = Number(!term(7));
    else if (env.has(token)) a = env.get(token)!;
    else {
      a = Number(token);
      if (!Number.isFinite(a)) throw invalid();
    }
    while ((precedence.get(tokens[i]) ?? -1) >= level) {
      const op = tokens[i++];
      a = combine(op, a, term(precedence.get(op)! + 1));
    }
    if (!level && tokens[i] === '?') {
      i++;
      const yes = term(0);
      if (tokens[i++] !== ':') throw invalid();
      const no = term(0);
      a = a ? yes : no;
    }
    return a;
  }
  const value = term(0);
  if (i !== tokens.length) throw invalid();
  return bounded(value);
}
export function escapeText(value: string) {
  return value.replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;');
}

const canonical = (name: string) => name.trim().replace(/\s+/g, ' ').toLowerCase();

async function stockTemplate(name: string): Promise<unknown> {
  const { default: models } = await import('./templates.json');
  const search = canonical(name);
  const alias = search === 'p dots small' ? 'p dots s' : search;
  const key = Object.keys(models).find((k) => canonical(k) === alias);
  return key ? (models as Record<string, unknown>)[key] : undefined;
}

// A document's verified files are immutable for the lifetime of its open reader.
export class DocumentTemplates {
  private readonly paths = new Map<string, string | null>();
  private last?: { name: string; width: number; height: number; baseHeight: number; svg: string };

  constructor(
    files: readonly string[],
    private readonly readModel: (path: string, signal: AbortSignal) => Promise<unknown>,
  ) {
    for (const path of files) {
      if (!path.endsWith('.template')) continue;
      const name = path.slice(path.lastIndexOf('/') + 1, -'.template'.length);
      this.paths.set(name, this.paths.has(name) ? null : path);
    }
  }

  // Use native scene dimensions before rounding to PDF points. The screen
  // stays the same height while repetitions fill the scrolled page.
  async render(name: string, width: number, height: number, signal: AbortSignal, baseHeight = height) {
    signal.throwIfAborted();
    name = name.trim();
    if (!name || name.toLowerCase() === 'blank') return '';
    const cached = this.last;
    if (
      cached &&
      cached.name === name &&
      cached.width === width &&
      cached.height === height &&
      cached.baseHeight === baseHeight
    )
      return cached.svg;
    const stem = name.replace(/:[pl]$/, '');
    const path = this.paths.get(stem);
    if (path === null) throw Error('Multiple templates share this name.');
    const model = path === undefined ? await stockTemplate(stem) : await this.readModel(path, signal);
    signal.throwIfAborted();
    const svg = templateSVG(model, width, height, baseHeight);
    // Pages commonly share one paper size and pattern. Bound retained custom artwork.
    if (svg.length <= 512 * 1024) this.last = { name, width, height, baseHeight, svg };
    return svg;
  }
}

// Coordinates in the desktop drawing are single precision. Keep short decimal
// values legible when they represent the same point at that precision.
function coordinate(value: number) {
  if (Math.abs(value) < 1e-10) return 0;
  const point = Math.fround(bounded(value));
  const short = Math.round(value * 10000) / 10000;
  return Math.fround(short) === point ? short : Number(point.toPrecision(9));
}

function color(raw: unknown, fallback: string, channel: 'fill' | 'stroke', colors: Map<string, string>) {
  if (raw !== undefined && (typeof raw !== 'string' || raw.length > 512)) throw invalid();
  const key = raw?.trim();
  const value = key === undefined ? fallback : (colors.get(key) ?? key);
  if (!/^(?:#[\da-f]{3}(?:[\da-f]{3}(?:[\da-f]{2})?)?|black|white|transparent|none)$/i.test(value))
    throw invalid();
  const alpha = value.startsWith('#') && value.length === 9 ? parseInt(value.slice(7), 16) : 255;
  const paint = value.startsWith('#') ? value.slice(0, 7) : value.toLowerCase();
  const opacity = alpha === 255 ? '' : ` ${channel}-opacity="${alpha / 255}"`;
  return ` ${channel}="${paint}"${opacity}`;
}

type Get = (value: unknown, fallback?: number) => number;
type Charge = (amount: number) => void;

// Resolve implicit SVG coordinates so both the PDF writer and the screen
// renderer receive the same explicit sequence of steps.
function pathData(data: unknown[], ox: number, oy: number, get: Get, dash: number[], charge: Charge) {
  charge(data.length);
  const out: (string | number)[] = [];
  let command = '',
    i = 0;
  let x = 0,
    y = 0,
    startX = 0,
    startY = 0,
    length = 0,
    pieces = 1;
  while (i < data.length) {
    const token = data[i];
    if (typeof token === 'string' && token.length > 512) throw invalid();
    const word = typeof token === 'string' ? token.trim() : '';
    if (/^[MLCZ]$/.test(word)) {
      i++;
      command = word;
      if (command === 'Z') {
        out.push(command);
        length += Math.hypot(x - startX, y - startY);
        x = startX;
        y = startY;
        pieces++;
      }
      continue;
    }
    if (!command || command === 'Z') throw invalid();
    out.push(command);
    for (let num = 0; num < (command === 'C' ? 3 : 1); num++) {
      if (i + 1 >= data.length) throw invalid();
      const xx = coordinate(ox + get(data[i++])),
        yy = coordinate(oy + get(data[i++]));
      if (command === 'M') {
        startX = xx;
        startY = yy;
        pieces++;
      } else if (dash.length) length += Math.hypot(x - xx, y - yy);
      x = xx;
      y = yy;
      out.push(x, y);
    }
    if (command === 'M') command = 'L';
  }
  if (dash.length) {
    const period = dash.reduce((sum, d) => sum + d, 0);
    if (period < 0.5 || dash.some((d) => d < 0)) throw invalid();
    // A cubic's control polygon bounds the length of the actual curve.
    charge((Math.floor(length / period) + pieces) * dash.length);
  }
  return out.join(' ');
}

function tiles(rule: unknown, start: number, step: number, end: number, get: Get) {
  if (typeof rule === 'string' && rule.length > 512) throw invalid();
  const keyword = typeof rule === 'string' ? rule.trim() : rule;
  if (keyword === undefined || step <= 0) return [0, 0];
  const forward = Math.ceil((end - start) / step) - 1,
    backward = Math.floor(-start / step);
  switch (keyword) {
    case 'infinite':
      return [Math.min(backward, forward), forward];
    case 'down':
    case 'right':
    case 'across':
      return [0, Math.max(0, forward)];
    case 'up':
    case 'left':
      return [Math.min(0, backward), 0];
    default:
      return [0, Math.max(0, Math.trunc(get(rule)) - 1)];
  }
}

function templateSVG(model: unknown, width: number, height: number, baseHeight: number): string {
  if (!isRecord(model) || !Array.isArray(model.items)) throw invalid();
  if (![width, height, baseHeight].every((n) => Number.isFinite(n) && n > 0) || height < baseHeight)
    throw invalid();
  width = Math.fround(width);
  height = Math.fround(height);
  baseHeight = Math.fround(baseHeight);
  // Templates are authored on the upright screen. On a landscape page their
  // origin moves right, keeping the same paper coordinates and margin spacing.
  const w = Math.min(width, baseHeight),
    h = Math.max(width, baseHeight);
  const shift = (width - w) / 2;
  const env = new Map(
    Object.entries({
      templateWidth: w,
      templateHeight: h,
      parentWidth: w,
      parentHeight: h,
      paperOriginX: (w - h) / 2,
      paperOriginY: 0,
      pageLeft: -shift,
    }),
  );
  let budget = 4_000_000,
    tileBudget = 200_000,
    remaining = 8 << 20;
  const charge: Charge = (amount) => {
    budget -= amount;
    if (!(budget >= 0)) throw invalid();
  };
  const get: Get = (v, fallback = 0) => {
    if (v === undefined) return fallback;
    if (typeof v === 'string') charge(v.length);
    return evaluate(v, env);
  };
  const colors = new Map<string, string>();
  const reserved = new Set([...env.keys(), 'textWidth']);
  if (model.constants != null) {
    if (!Array.isArray(model.constants) || model.constants.length > 256) throw invalid();
    for (const row of model.constants) {
      if (!isRecord(row)) throw invalid();
      for (const [k, v] of Object.entries(row)) {
        if (typeof v === 'string' && v.trim().startsWith('#')) {
          const hex = v.trim();
          if (!/^#[\da-f]{6}(?:[\da-f]{2})?$/i.test(hex)) throw invalid();
          colors.set(k, hex);
        } else if (!reserved.has(k)) env.set(k, get(v));
      }
    }
  }
  const out: string[] = [];
  function append(svg: string) {
    remaining -= svg.length;
    if (remaining < 0) throw invalid();
    out.push(svg);
  }
  let measure: OffscreenCanvasRenderingContext2D | CanvasRenderingContext2D | null | undefined;
  function paint(items: unknown[], ox: number, oy: number, depth: number) {
    if (depth > 32) throw invalid();
    for (const item of items) {
      charge(1);
      if (!isRecord(item)) continue;
      if (item.type === 'path') {
        if (!Array.isArray(item.data) || item.data.length > 8192) throw invalid();
        const rawDash = item.strokeDash ?? [];
        if (!Array.isArray(rawDash) || rawDash.length > 256) throw invalid();
        const dash = rawDash.map((v) => coordinate(get(v)));
        const d = pathData(item.data, ox, oy, get, dash, charge);
        if (!d) continue;
        const strokeWidth = get(item.strokeWidth, 0.5);
        if (strokeWidth < 0) throw invalid();
        const defaultStroke =
          item.strokeWidth === undefined ? '#c0c0c0' : strokeWidth === 0 ? 'none' : 'black';
        const stroke = color(item.strokeColor, defaultStroke, 'stroke', colors);
        const fill = color(item.fillColor, 'none', 'fill', colors);
        const pattern = dash.length ? ` stroke-dasharray="${dash.join(' ')}"` : '';
        const line = coordinate(Math.max(strokeWidth, 0.5));
        append(
          `<path d="${d}"${stroke}${fill} stroke-width="${line}" stroke-linecap="square" stroke-linejoin="bevel"${pattern}/>`,
        );
      } else if (item.type === 'text') {
        if (typeof item.text !== 'string') continue;
        if (item.text.length > 256) throw invalid();
        const position = isRecord(item.position) ? item.position : {};
        const size = coordinate(get(item.fontSize, 24));
        if (size <= 0) throw invalid();
        const weight = item.bold === true ? 700 : 400;
        const family = 'NotebookSans, sans-serif';
        // Stock labels have the desktop's fixed measurements. Only custom
        // templates referring to textWidth require a local measurement.
        if ([position.x, position.y].some((v) => typeof v === 'string' && v.includes('textWidth'))) {
          measure ??=
            typeof document === 'undefined'
              ? new OffscreenCanvas(1, 1).getContext('2d')
              : document.createElement('canvas').getContext('2d');
          if (!measure) throw invalid();
          measure.font = `${weight} ${size}px ${family}`;
          const metrics = measure.measureText(item.text);
          env.set('textWidth', Math.round(metrics.actualBoundingBoxLeft + metrics.actualBoundingBoxRight));
        }
        const x = coordinate(ox + get(position.x)),
          y = coordinate(oy + get(position.y));
        env.delete('textWidth');
        // oxlint-disable-next-line no-control-regex
        const text = escapeText(item.text.replace(/[\x00-\x08\x0b-\x1f\x7f-\x9f]/g, ''));
        append(
          `<text x="${x}" y="${y}" font-size="${size}" font-family="${family}" font-weight="${weight}" fill="#000000">${text}</text>`,
        );
      } else if (item.type === 'group') {
        const box = isRecord(item.boundingBox) ? item.boundingBox : {},
          repeat = isRecord(item.repeat) ? item.repeat : {};
        const pw = env.get('parentWidth')!,
          ph = env.get('parentHeight')!;
        const x = ox + get(box.x),
          y = oy + get(box.y),
          stepX = get(box.width, pw),
          stepY = get(box.height, ph);
        const [top, bottom] = tiles(repeat.rows, y, stepY, height, get),
          [left, right] = tiles(repeat.columns, x, stepX, width, get);
        if (![top, bottom, left, right].every((n) => Math.abs(n) < 2 ** 30)) throw invalid();
        tileBudget -= (bottom - top + 1) * (right - left + 1);
        if (tileBudget < 0) throw invalid();
        const children = Array.isArray(item.children) ? item.children : [];
        env.set('parentWidth', stepX);
        env.set('parentHeight', stepY);
        for (let r = top; r <= bottom; r++)
          for (let c = left; c <= right; c++) paint(children, x + c * stepX, y + r * stepY, depth + 1);
        env.set('parentWidth', pw);
        env.set('parentHeight', ph);
      }
    }
  }
  paint(model.items, shift, 0, 0);
  return out.join('');
}
