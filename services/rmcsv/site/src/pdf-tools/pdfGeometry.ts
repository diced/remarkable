import { PDFArray, type PDFDocument, PDFName, PDFNumber, type PDFPage, type PDFRef } from 'pdf-lib';

// A PDF rectangle can specify either pair of opposite corners. Normalize the
// inherited coordinates before intersecting them, as PDF.js does.
function pageBox(page: PDFPage, name: PDFName) {
  const box = page.doc.context.lookup(page.node.getInheritableAttribute(name));
  if (!(box instanceof PDFArray) || box.size() !== 4) return;
  const [x1, y1, x2, y2] = box.asArray().map((entry) => {
    const value = page.doc.context.lookup(entry);
    return value instanceof PDFNumber ? value.asNumber() : NaN;
  });
  if (![x1, y1, x2, y2].every(Number.isFinite) || x1 === x2 || y1 === y2) return;
  return { x: Math.min(x1, x2), y: Math.min(y1, y2), width: Math.abs(x2 - x1), height: Math.abs(y2 - y1) };
}

export function userUnit(page: PDFPage) {
  const value = page.node.lookup(PDFName.of('UserUnit'));
  return value instanceof PDFNumber && value.asNumber() > 0 ? value.asNumber() : 1;
}

export function visibleBox(page: PDFPage) {
  // PDF.js falls back to US Letter for a missing or empty MediaBox.
  const media = pageBox(page, PDFName.MediaBox) ?? { x: 0, y: 0, width: 612, height: 792 };
  const crop = pageBox(page, PDFName.CropBox);
  if (!crop) return media;
  const x = Math.max(crop.x, media.x),
    y = Math.max(crop.y, media.y);
  const w = Math.min(crop.x + crop.width, media.x + media.width) - x;
  const h = Math.min(crop.y + crop.height, media.y + media.height) - y;
  return w > 0 && h > 0 ? { x, y, width: w, height: h } : media;
}

export function pageRotation(page: PDFPage) {
  const angle = ((page.getRotation().angle % 360) + 360) % 360;
  return angle % 90 === 0 ? angle : 0; // PDF.js ignores non-right-angle rotations.
}

export function ensurePageContents(output: PDFDocument) {
  // The PDF spec permits an absent Contents for a blank page, but Quartz
  // reports a decoding error and pdf-lib cannot embed it in another PDF.
  // Share one empty stream for blank inserts and blank source pages.
  let blank: PDFRef | undefined;
  for (const page of output.getPages()) {
    if (!page.node.Contents()) {
      blank ??= output.context.register(output.context.stream('q Q'));
      page.node.set(PDFName.Contents, blank);
    }
  }
}
