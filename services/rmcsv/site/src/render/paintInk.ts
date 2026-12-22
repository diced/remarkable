import { pointsPerUnit, type Artwork } from './artwork';
import { orderedInk } from './orderedInk';
import { waitForSignal } from '../lib/waitForSignal';

// On an opaque sheet the browser can undo an eraser by restoring the
// original pixels in the erased region. A canvas pattern snapshots those
// pixels without encoding the sheet or reading it back into JavaScript.
function backdrop(ctx: CanvasRenderingContext2D) {
  const pattern = ctx.createPattern(ctx.canvas, 'no-repeat');
  if (!pattern) throw Error('Could not capture the background of this sheet.');
  pattern.setTransform(ctx.getTransform().inverse());
  return (cut: Path2D, width: number) => {
    if (width) {
      ctx.lineWidth = width;
      ctx.lineCap = ctx.lineJoin = 'round';
      ctx.strokeStyle = pattern;
      ctx.stroke(cut);
    } else {
      ctx.fillStyle = pattern;
      ctx.fill(cut);
    }
  };
}

export async function paintInk(ctx: CanvasRenderingContext2D, art: Artwork, signal: AbortSignal) {
  signal.throwIfAborted();
  const painted = await orderedInk<Path2D, HTMLImageElement>(
    ctx,
    art.ink!,
    art.width / pointsPerUnit,
    art.height / pointsPerUnit,
    {
      Path: Path2D,
      async image(url) {
        const image = new Image();
        image.src = url;
        await waitForSignal(image.decode(), signal);
        return image;
      },
      missingImage() {
        signal.throwIfAborted();
        const warning = 'A captured image is unavailable.';
        if (!art.warnings.includes(warning)) art.warnings.push(warning);
      },
      backdrop: () => backdrop(ctx),
    },
  );
  signal.throwIfAborted();
  return painted;
}
