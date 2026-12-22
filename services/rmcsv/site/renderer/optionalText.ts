import type { PDFDocumentProxy, PDFPageProxy } from 'pdfjs-dist/legacy/build/pdf.mjs';
import type { TextItem } from 'pdfjs-dist/types/src/display/api';
import type { OptionalContentConfig } from 'pdfjs-dist/types/src/display/optional_content_config';

// PDF.js exposes layer membership in the display operators, but the text
// stream supplies only the /OC boundaries (its id is an unrelated MCID).
// Never try to identify a layer by matching the text or its coordinates.
export function pdfTextReader(pdf: PDFDocumentProxy | undefined, warnings: Set<string>) {
  let config: OptionalContentConfig | null | undefined;
  function unavailable() {
    warnings.add('Some PDF text was omitted because its layer visibility could not be verified.');
    return { items: [] };
  }
  return async (page: PDFPageProxy) => {
    if (config === undefined) {
      const layers = await pdf?.getOptionalContentConfig().catch(() => null);
      if (!layers) return unavailable();
      config = layers.getOrder() ? layers : null;
    }
    if (!config) return page.getTextContent();
    const { AnnotationMode, OPS } = await import('pdfjs-dist/legacy/build/pdf.mjs');
    const ops = await page.getOperatorList({ annotationMode: AnnotationMode.DISABLE }).catch(() => null);
    if (!ops) return unavailable();
    const visibility: boolean[] = [];
    for (let i = 0; i < ops.fnArray.length; i++) {
      if (ops.fnArray[i] !== OPS.beginMarkedContentProps) continue;
      const [tag, group] = ops.argsArray[i];
      if (tag !== 'OC') continue;
      if (!group || (group.type === 'OCG' && !config.getGroup(group.id))) return unavailable();
      visibility.push(config.isVisible(group) === true);
    }
    if (!visibility.includes(false)) return page.getTextContent();

    const content = await page.getTextContent({ includeMarkedContent: true });
    const items: TextItem[] = [];
    let depth = 0,
      hidden = 0,
      position = 0;
    for (const item of content.items) {
      if ('str' in item) {
        if (!hidden) items.push(item);
      } else if (item.type === 'endMarkedContent') {
        if (!depth) return unavailable();
        if (hidden === depth) hidden = 0;
        depth--;
      } else {
        depth++;
        if (item.type === 'beginMarkedContentProps' && 'tag' in item && item.tag === 'OC') {
          const visible = visibility[position++];
          if (!hidden && !visible) hidden = depth;
        }
      }
    }
    // A Form XObject can have its own /OC wrapper. It has no counterpart
    // in getTextContent. A mismatch makes the whole PDF text layer ambiguous.
    if (depth || position !== visibility.length) return unavailable();
    return { items };
  };
}
