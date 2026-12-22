import { shapes, type Shape } from '../export/shapes';

type Context<P, Image> = Pick<
  CanvasRenderingContext2D,
  | 'save'
  | 'restore'
  | 'translate'
  | 'transform'
  | 'scale'
  | 'lineWidth'
  | 'lineJoin'
  | 'lineCap'
  | 'miterLimit'
  | 'globalAlpha'
  | 'globalCompositeOperation'
> & {
  canvas: { width: number; height: number };
  fillStyle: unknown;
  strokeStyle: unknown;
  clip(path: P, rule?: CanvasFillRule): void;
  fill(path: P): void;
  stroke(path: P): void;
  drawImage(image: Image, x: number, y: number, w: number, h: number): void;
};
type Erase<P> = (cut: P, width: number) => void;
type Painter<P, Image> = {
  Path: new (d?: string) => P;
  image(url: string): Promise<Image>;
  missingImage(): void;
  omitMarkers?: boolean;
} & ({ difference(box: P, cut: P): P; outline(line: P, width: number): P } | { backdrop(): Erase<P> });

// Several erasers in a layer all share one backdrop. Bound simultaneously
// live snapshots when separate erased groups are nested inside one another.
function nestedMasks(node: Shape, remaining: number, parentMask = false): boolean {
  const mask = node.attrs.has('mask');
  if (mask && !parentMask && --remaining < 0) return true;
  return node.children.some((child) => nestedMasks(child, remaining, mask));
}

function path<P extends CanvasPath>(node: Shape, Path: new (d?: string) => P): P {
  const attr = (key: string) => node.getAttribute(key)!;
  const line = new Path();
  switch (node.localName) {
    case 'path':
      return new Path(attr('d'));
    case 'rect':
      line.rect(Number(attr('x')), Number(attr('y')), Number(attr('width')), Number(attr('height')));
      break;
    case 'circle':
      line.arc(Number(attr('cx')), Number(attr('cy')), Number(attr('r')), 0, 2 * Math.PI);
      break;
    case 'polygon':
    case 'polyline': {
      const xy = attr('points')
        .trim()
        .split(/[\s,]+/)
        .map(Number);
      line.moveTo(xy[0], xy[1]);
      for (let i = 2; i < xy.length; i += 2) line.lineTo(xy[i], xy[i + 1]);
      if (node.localName === 'polygon') line.closePath();
      break;
    }
    default:
      throw Error('Unsupported ink primitive.');
  }
  return line;
}

// Draw only the ink produced by assembleNativeScene. A separate SVG image
// would isolate markers from the PDF, or from earlier ink inside a mask.
export async function orderedInk<P extends CanvasPath, Image extends { width: number; height: number }>(
  ctx: Context<P, Image>,
  ink: string,
  width: number,
  height: number,
  painter: Painter<P, Image>,
) {
  const root = shapes(ink, true);
  if (!root) throw Error('Invalid page artwork.');
  if ('backdrop' in painter && ink.includes('<mask ') && nestedMasks(root, 2)) return false;
  const { Path } = painter;
  const clips = new Map<string, P>();
  const masks = new Map<string, { cut: P; width: number }>();
  const assets = new Map<string, string>();
  const images = new Map<string, Image>();
  let pixels = 0;
  // Decode a capture when its placement is reached. A small compressed
  // attachment can decode to millions of pixels, so limit the reuse cache.
  async function capture(id: string) {
    const cached = images.get(id);
    if (cached) return cached;
    const url = assets.get(id);
    if (!url) return;
    try {
      const image = await painter.image(url);
      const size = image.width * image.height;
      if (pixels + size > 16_000_000) {
        images.clear();
        pixels = 0;
      }
      images.set(id, image);
      pixels += size;
      return image;
    } catch {
      assets.delete(id);
      painter.missingImage();
    }
  }
  const scale = Math.min(ctx.canvas.width / width, ctx.canvas.height / height);
  ctx.save();
  ctx.translate((ctx.canvas.width - width * scale) / 2, (ctx.canvas.height - height * scale) / 2);
  ctx.scale(scale, scale);
  async function visit(node: Shape, backdrop?: Erase<P>): Promise<void> {
    const attr = (key: string) => node.getAttribute(key)!;
    if (node.localName === 'defs') {
      for (const child of node.children) {
        const id = child.getAttribute('id')!;
        if (child.localName === 'image') {
          const url = child.getAttribute('href')!;
          if (!/^data:image\/(?:png|jpeg|webp);base64,/.test(url)) throw Error('Invalid capture image.');
          assets.set(id, url);
        } else if (child.localName === 'mask') {
          const [bounds, shape] = child.children;
          const cut = path(shape, Path);
          const width = shape.localName === 'polyline' ? Number(shape.getAttribute('stroke-width')) : 0;
          if ('difference' in painter)
            clips.set(id, painter.difference(path(bounds, Path), width ? painter.outline(cut, width) : cut));
          else masks.set(id, { cut, width });
        }
      }
      return;
    }
    if (node.localName === 'clipPath') {
      clips.set(attr('id'), path(node.children[0], Path));
      return;
    }
    // An export pass can omit the stroke inside a texture or capture clip.
    if (node.localName === 'g' && !node.children.length) return;
    ctx.save();
    try {
      const transform = attr('transform');
      if (transform) {
        const v = transform
          .slice(transform.indexOf('(') + 1, -1)
          .split(' ')
          .map(Number);
        if (transform.startsWith('translate(')) ctx.translate(v[0], v[1]);
        else if (transform.startsWith('matrix(')) ctx.transform(v[0], v[1], v[2], v[3], v[4], v[5]);
        else throw Error('Unsupported ink placement.');
      }
      const ref = attr('mask') || attr('clip-path');
      const key = ref?.slice(5, -1);
      const mask = key && masks.get(key);
      if (mask && 'backdrop' in painter) {
        // Erasers wrap all preceding siblings. An unbroken chain of cuts
        // shares the same underlying sheet, even with hundreds of strokes.
        const restore = backdrop ?? painter.backdrop();
        for (const child of node.children) await visit(child, restore);
        restore(mask.cut, mask.width);
        return;
      }
      if (key) {
        const clip = clips.get(key);
        if (!clip) throw Error('Missing ink clip.');
        // Each ballpoint clip contains thousands of one-unit scanlines. On the
        // native canvas, intersecting them with the page clip is expensive.
        // Clip to the pen outline instead and fill the same texture through it.
        if ('outline' in painter && key.startsWith('ballpoint-')) {
          const pen = node.children[0];
          const shape = path(pen, Path);
          const width = Number(pen.getAttribute('stroke-width'));
          ctx.clip(width ? painter.outline(shape, width) : shape);
          ctx.globalAlpha = Number(pen.getAttribute('opacity') ?? 1);
          ctx.fillStyle = pen.getAttribute(width ? 'stroke' : 'fill');
          ctx.fill(clip);
          return;
        }
        ctx.clip(clip, attr('mask') ? 'evenodd' : 'nonzero');
      }
      switch (node.localName) {
        case 'svg':
        case 'g':
          if (node.localName === 'svg') {
            const bounds = new Path();
            bounds.rect(0, 0, Number(attr('width')), Number(attr('height')));
            ctx.clip(bounds);
          }
          for (const child of node.children) await visit(child);
          return;
        case 'use': {
          const image = await capture(attr('href').slice(1));
          if (image) ctx.drawImage(image, 0, 0, 1, 1);
          return;
        }
      }
      if (attr('style') === 'mix-blend-mode:darken') {
        if (painter.omitMarkers) return;
        ctx.globalCompositeOperation = 'darken';
      }
      ctx.globalAlpha = Number(attr('opacity') ?? 1);
      const shape = path(node, Path);
      if (attr('fill') && attr('fill') !== 'none') {
        ctx.fillStyle = attr('fill');
        ctx.globalAlpha *= Number(attr('fill-opacity') ?? 1);
        ctx.fill(shape);
      }
      if (attr('stroke')) {
        ctx.strokeStyle = attr('stroke');
        ctx.lineWidth = Number(attr('stroke-width'));
        ctx.lineJoin = attr('stroke-linejoin') === 'round' ? 'round' : 'miter';
        ctx.lineCap = attr('stroke-linecap') === 'round' ? 'round' : 'butt';
        ctx.miterLimit = Number(attr('stroke-miterlimit') ?? 4);
        ctx.stroke(shape);
      }
    } finally {
      ctx.restore();
    }
  }
  try {
    await visit(root);
    return true;
  } finally {
    ctx.restore();
  }
}
