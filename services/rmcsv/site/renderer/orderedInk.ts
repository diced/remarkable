import { loadImage, Path2D, PathOp, StrokeCap, StrokeJoin, type SKRSContext2D } from '@napi-rs/canvas';
import { orderedInk } from '../src/render/orderedInk';

// The native canvas can subtract paths directly, even on transparent PDF overlays.
export function drawInk(
  ctx: SKRSContext2D,
  ink: string,
  width: number,
  height: number,
  warnings: Set<string>,
  omitMarkers: boolean,
) {
  return orderedInk<Path2D, Awaited<ReturnType<typeof loadImage>>>(ctx, ink, width, height, {
    Path: Path2D,
    image: (url) => loadImage(Buffer.from(url.slice(url.indexOf(',') + 1), 'base64')),
    missingImage: () => warnings.add('A captured image is unavailable.'),
    outline(line, width) {
      return line.stroke({ width, cap: StrokeCap.Round, join: StrokeJoin.Round });
    },
    difference(box, cut) {
      return box.op(cut, PathOp.Difference);
    },
    omitMarkers,
  });
}
