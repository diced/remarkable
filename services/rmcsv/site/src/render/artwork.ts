import type { NativeScene } from './native';
import type { DocumentTemplates } from './templates';

export const pointsPerUnit = 0.317180616;

export interface Artwork {
  svg: string;
  ink?: string;
  typed?: string;
  pattern?: string;
  width: number;
  height: number;
  warnings: string[];
  documentVisible: boolean;
  sourceX: number;
  sourceY: number;
}

export type PaperLayer = 'pattern' | 'typed';

export function sheetSVG({ width, height }: { width: number; height: number }, content: string) {
  return (
    '<svg xmlns="http://www.w3.org/2000/svg" width="' +
    width +
    '" height="' +
    height +
    '" viewBox="0 0 ' +
    width / pointsPerUnit +
    ' ' +
    height / pointsPerUnit +
    '">' +
    content +
    '</svg>'
  );
}

interface Sheet {
  width: number;
  height: number;
  native: NativeScene | null;
  source: boolean;
  backgroundOnly?: boolean;
  template?: string | null;
  patterns: DocumentTemplates;
  signal: AbortSignal;
}

// Compose one display-oriented sheet for both the reader and the MCP worker.
// Native notebook paper rounds to whole PDF points and centres the ink at
// its physical scale. PDF backgrounds retain their exact rotated crop size.
export async function composeArtwork(sheet: Sheet) {
  const { native, source, template, signal } = sheet;
  signal.throwIfAborted();
  const width = native?.width ?? sheet.width,
    height = native?.height ?? sheet.height;
  if (!(width > 0 && height > 0 && width <= 100_000 && height <= 100_000)) throw Error('Invalid page size.');
  const paper = (length: number) =>
    source ? length * pointsPerUnit : Math.max(1, Math.round(length * pointsPerUnit));
  const sheetWidth = paper(width),
    sheetHeight = paper(height);
  const viewWidth = sheetWidth / pointsPerUnit;
  const warnings = [...(native?.warnings ?? [])];
  let pattern = '';
  if (!source && native?.backgroundVisible !== false && template) {
    try {
      pattern = await sheet.patterns.render(template, width, height, signal, native?.baseHeight ?? height);
    } catch {
      signal.throwIfAborted();
      warnings.push('The page template could not be rendered.');
    }
  }
  signal.throwIfAborted();
  function place(content?: string) {
    if (!content || sheet.backgroundOnly) return '';
    return source
      ? content
      : '<g transform="translate(' + (viewWidth - width) / 2 + ' 0)">' + content + '</g>';
  }
  const ink = place(native?.svg),
    typed = place(native?.typed);
  const paperColor = source ? '' : '<rect width="100%" height="100%" fill="white"/>';
  return {
    pattern,
    typed,
    ink,
    sourceX: (native?.offsetX ?? 0) * pointsPerUnit,
    sourceY: (native?.offsetY ?? 0) * pointsPerUnit,
    documentVisible: native?.documentVisible ?? true,
    width: sheetWidth,
    height: sheetHeight,
    warnings,
    svg: sheetSVG({ width: sheetWidth, height: sheetHeight }, paperColor + pattern + typed + ink),
  };
}
