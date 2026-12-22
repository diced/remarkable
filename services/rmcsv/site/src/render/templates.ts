import { isRecord } from '../protocol/types';

type Variables = Map<string, number>;
const invalid = () => Error('This page template uses an unsupported or oversized drawing.');
const precedence: Record<string, number> = {
  '||': 1,
  '&&': 2,
  '==': 3,
  '!=': 3,
  '<': 4,
  '<=': 4,
  '>': 4,
  '>=': 4,
  '+': 5,
  '-': 5,
  '*': 6,
  '/': 6,
};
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
    case '<':
      return Number(a < b);
    case '>':
      return Number(a > b);
    case '<=':
      return Number(a <= b);
    case '>=':
      return Number(a >= b);
    case '==':
      return Number(a === b);
    case '!=':
      return Number(a !== b);
    case '&&':
      return Number(Boolean(a && b));
    case '||':
      return Number(Boolean(a || b));
    default:
      throw invalid();
  }
}
function evaluate(raw: unknown, env: Variables): number {
  if (typeof raw === 'number' && Number.isFinite(raw) && Math.abs(raw) <= 1e7) return raw;
  if (typeof raw !== 'string' || raw.length > 512) throw invalid();
  const tokens = raw.match(/(?:\d+(?:\.\d*)?|\.\d+)|[A-Za-z_]\w*|<=|>=|==|!=|&&|\|\||[()+*/<>?:-]/g) ?? [];
  if (tokens.join('') !== raw.replace(/\s/g, '') || tokens.length > 128) throw invalid();
  let i = 0;
  function term(level: number): number {
    const token = tokens[i++];
    let a: number;
    if (token === '(') {
      a = term(0);
      if (tokens[i++] !== ')') throw invalid();
    } else if (token === '-') a = -term(7);
    else if (env.has(token)) a = env.get(token)!;
    else {
      a = Number(token);
      if (!Number.isFinite(a)) throw invalid();
    }
    while ((precedence[tokens[i]] ?? -1) >= level) {
      const op = tokens[i++];
      a = combine(op, a, term(precedence[op] + 1));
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
  if (i !== tokens.length || !Number.isFinite(value) || Math.abs(value) > 1e7) throw invalid();
  return value;
}
export function escapeText(value: string) {
  return value.replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;');
}
function color(raw: unknown, fallback: string) {
  if (raw === undefined) return fallback;
  if (typeof raw === 'string' && /^(?:#[\da-f]{3}(?:[\da-f]{3})?|black|white|transparent|none)$/i.test(raw))
    return raw;
  throw invalid();
}
async function stockTemplate(name: string): Promise<unknown> {
  const { default: models } = await import('./templates.json');
  return Object.hasOwn(models, name) ? (models as Record<string, unknown>)[name] : undefined;
}
// A document's verified files are immutable for the lifetime of its open reader.
export class DocumentTemplates {
  private readonly paths = new Map<string, string | null>();
  private last?: { name: string; width: number; height: number; svg: string };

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

  async render(name: string, width: number, height: number, signal: AbortSignal) {
    signal.throwIfAborted();
    const cached = this.last;
    if (cached && cached.name === name && cached.width === width && cached.height === height)
      return cached.svg;
    const path = this.paths.get(name);
    if (path === null) throw Error('Multiple templates share this name.');
    const model = path === undefined ? await stockTemplate(name) : await this.readModel(path, signal);
    signal.throwIfAborted();
    const svg = templateSVG(model, width, height);
    // Pages commonly share one paper size and pattern. Bound retained custom artwork.
    if (svg.length <= 512 * 1024) this.last = { name, width, height, svg };
    return svg;
  }
}

function templateSVG(model: unknown, width: number, height: number): string {
  if (!isRecord(model) || !Array.isArray(model.items)) throw invalid();
  const env = new Map(
    Object.entries({
      templateWidth: width,
      templateHeight: height,
      parentWidth: width,
      parentHeight: height,
      paperOriginX: (width - height) / 2,
      paperOriginY: 0,
    }),
  );
  const get = (v: unknown, fallback = 0) => evaluate(v ?? fallback, env);
  if (model.constants !== undefined) {
    if (!Array.isArray(model.constants) || model.constants.length > 256) throw invalid();
    for (const row of model.constants) {
      if (!isRecord(row)) throw invalid();
      for (const [k, v] of Object.entries(row)) env.set(k, get(v));
    }
  }
  let budget = 150000;
  const out: string[] = [];
  function paint(items: unknown, ox: number, oy: number, depth: number) {
    if (!Array.isArray(items) || depth > 20) throw invalid();
    for (const item of items) {
      if (!isRecord(item) || --budget < 0) throw invalid();
      if (item.type === 'path') {
        if (!Array.isArray(item.data) || item.data.length > 8192) throw invalid();
        budget -= item.data.length;
        if (budget < 0) throw invalid();
        const d = item.data.map((v) => (typeof v === 'string' && /^[MLCZ]$/.test(v) ? v : get(v))).join(' ');
        const fill = color(item.fillColor, 'none');
        out.push(
          `<path transform="translate(${ox} ${oy})" d="${d}" stroke="${color(item.strokeColor, item.strokeWidth !== undefined ? 'black' : fill === 'none' ? '#c0c0c0' : 'none')}" stroke-width="${get(item.strokeWidth, 0.5)}" fill="${fill}"/>`,
        );
      } else if (item.type === 'text') {
        if (!isRecord(item.position) || typeof item.text !== 'string' || item.text.length > 256)
          throw invalid();
        const size = get(item.fontSize, 24);
        const measure =
          typeof document === 'undefined'
            ? new OffscreenCanvas(1, 1).getContext('2d')
            : document.createElement('canvas').getContext('2d');
        if (measure) measure.font = size + 'px sans-serif';
        env.set('textWidth', measure?.measureText(item.text).width ?? (size * item.text.length) / 2);
        out.push(
          `<text x="${ox + get(item.position.x)}" y="${oy + get(item.position.y)}" font-family="sans-serif" font-size="${size}">${escapeText(item.text)}</text>`,
        );
      } else if (item.type === 'group') {
        const box = isRecord(item.boundingBox) ? item.boundingBox : {},
          repeat = isRecord(item.repeat) ? item.repeat : {};
        const pw = env.get('parentWidth')!,
          ph = env.get('parentHeight')!;
        const x = ox + get(box.x),
          y = oy + get(box.y),
          w = get(box.width) || pw,
          h = get(box.height) || ph;
        function repetitions(n: unknown, step: number, start: number, end: number) {
          if (step <= 0) throw invalid();
          const backward = n === 'up' || n === 'left';
          const total = backward
            ? Math.ceil(start / step) + 1
            : n === 'down' || n === 'right' || n === 'across'
              ? Math.ceil((end - start) / step)
              : get(n, 1);
          return { count: Math.max(1, Math.min(10000, Math.trunc(total))), step: backward ? -step : step };
        }
        const rows = repetitions(repeat.rows, h, y, height),
          cols = repetitions(repeat.columns, w, x, width);
        if ((budget -= rows.count * cols.count) < 0) throw invalid();
        env.set('parentWidth', w);
        env.set('parentHeight', h);
        for (let r = 0; r < rows.count; r++)
          for (let c = 0; c < cols.count; c++)
            paint(item.children, x + c * cols.step, y + r * rows.step, depth + 1);
        env.set('parentWidth', pw);
        env.set('parentHeight', ph);
      } else throw invalid();
    }
  }
  paint(model.items, 0, 0, 0);
  return out.join('');
}
