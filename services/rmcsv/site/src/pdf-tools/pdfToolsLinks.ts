import {
  PDFArray,
  PDFDict,
  PDFDocument,
  PDFHexString,
  PDFName,
  PDFNull,
  PDFNumber,
  PDFPage,
  PDFString,
  type PDFObject,
} from 'pdf-lib';

const name = PDFName.of;
const destKey = name('Dest'),
  actionKey = name('A'),
  annotsKey = name('Annots');

function text(object?: PDFObject) {
  if (object instanceof PDFName || object instanceof PDFString || object instanceof PDFHexString)
    return object.decodeText();
}

function nameTree(input: PDFDocument) {
  const entries = new Map<string, PDFObject>();
  const root = input.catalog.lookupMaybe(name('Names'), PDFDict)?.lookup(name('Dests'));
  const pending = [root],
    seen = new Set<PDFDict>();
  while (pending.length) {
    const dict = pending.pop();
    if (!(dict instanceof PDFDict) || seen.has(dict)) continue;
    seen.add(dict);
    const items = dict.lookupMaybe(name('Names'), PDFArray);
    if (items) {
      for (let i = 0; i + 1 < items.size(); i += 2) {
        const key = text(items.lookup(i)),
          value = items.lookup(i + 1);
        if (key && value) entries.set(key, value);
      }
    }
    const kids = dict.lookupMaybe(name('Kids'), PDFArray);
    if (kids) for (const kid of kids.asArray()) pending.push(input.context.lookup(kid));
  }
  return entries;
}

interface Link {
  target: number;
  view: PDFObject[];
  action: boolean;
}

// Strip page references before copying the page. Otherwise an annotation alone
// can cause pdf-lib to carry the contents of an omitted target into the file.
export function sourceLinks(input: PDFDocument) {
  let pageNumbers: Map<PDFObject, number> | undefined;
  let named: ReturnType<typeof nameTree> | undefined;
  const links = new Map<number, Map<number, Link>>();
  const prepared = new Set<number>();
  function prepare(number: number) {
    if (prepared.has(number)) return;
    prepared.add(number);
    const page = input.getPage(number - 1),
      original = page.node.Annots();
    if (!original) return;
    const kept = PDFArray.withContext(input.context),
      pageLinks = new Map<number, Link>();
    for (const value of original.asArray()) {
      const annotation = input.context.lookup(value);
      if (!(annotation instanceof PDFDict)) continue;
      const copy = annotation.clone();
      copy.delete(name('P'));
      const action = copy.lookupMaybe(actionKey, PDFDict);
      const goTo = action?.lookup(name('S')) === name('GoTo');
      if (copy.lookup(name('Subtype')) === name('Link') && (goTo || (!action && copy.has(destKey)))) {
        let dest = goTo ? action?.lookup(name('D')) : copy.lookup(destKey);
        const key = text(dest);
        if (key) {
          const legacy =
            dest instanceof PDFName
              ? input.catalog.lookupMaybe(name('Dests'), PDFDict)?.lookup(dest)
              : undefined;
          dest = legacy ?? (named ??= nameTree(input)).get(key);
        }
        if (dest instanceof PDFDict) dest = dest.lookup(name('D'));
        if (!(dest instanceof PDFArray) || dest.size() < 2 || dest.size() > 6) continue;
        pageNumbers ??= new Map(input.getPages().map((p, i) => [p.ref, i + 1]));
        const ref = dest.get(0),
          target = pageNumbers.get(ref);
        const view = dest
          .asArray()
          .slice(1)
          .map((object) => input.context.lookup(object));
        if (
          !target ||
          !(view[0] instanceof PDFName) ||
          !view.every((object): object is PDFObject => object !== undefined) ||
          !view.slice(1).every((object) => object instanceof PDFNumber || object === PDFNull)
        )
          continue;
        pageLinks.set(kept.size(), { target, view, action: !!goTo });
        copy.delete(destKey);
        copy.delete(actionKey);
      }
      kept.push(input.context.register(copy));
    }
    page.node.set(annotsKey, kept);
    if (pageLinks.size) links.set(number, pageLinks);
  }
  return { prepare, links };
}

type Box = ReturnType<PDFPage['getCropBox']>;

function destination(link: Link, targets: PDFPage[], own: PDFPage | undefined, cropped: Map<PDFPage, Box>) {
  let target = own ?? targets[0];
  const view = link.view;
  if (!cropped.size) return [target.ref, ...view];
  const mode = text(view[0]);
  const rectangle = mode === 'FitR';
  const xIndex = rectangle || mode === 'XYZ' || mode === 'FitV' || mode === 'FitBV' ? 1 : 0;
  const yIndex = rectangle || mode === 'XYZ' ? 2 : mode === 'FitH' || mode === 'FitBH' ? 1 : 0;
  const coordinate = (i: number) => (view[i] instanceof PDFNumber ? view[i].asNumber() : undefined);
  const x = coordinate(xIndex),
    y = coordinate(yIndex);
  if (x === undefined && y === undefined) return [target.ref, ...view];
  // A null coordinate leaves that axis unrestricted in an XYZ or fit view.
  const left = x ?? -Infinity,
    bottom = y ?? -Infinity;
  const right = rectangle ? coordinate(3) : (x ?? Infinity);
  const top = rectangle ? coordinate(4) : (y ?? Infinity);
  if (
    right === undefined ||
    top === undefined ||
    (rectangle && (x === undefined || y === undefined || right <= left || top <= bottom))
  )
    return [target.ref, ...view];

  // A spread link can straddle the fold or land inside a trimmed margin.
  // Prefer the largest visible part of a rectangle, then the nearest sheet.
  const score = (page: PDFPage) => {
    const box = cropped.get(page) ?? page.getCropBox();
    const r = box.x + box.width,
      t = box.y + box.height;
    const dx = Math.max(0, box.x - right, left - r),
      dy = Math.max(0, box.y - top, bottom - t);
    if (rectangle && !dx && !dy)
      return -(Math.min(r, right) - Math.max(box.x, left)) * (Math.min(t, top) - Math.max(box.y, bottom));
    return dx * dx + dy * dy;
  };
  if (targets.length > 1) {
    let best = score(target);
    const optimum = rectangle ? -(right - left) * (top - bottom) : 0;
    for (const page of targets) {
      if (best === optimum) break;
      if (page === target) continue;
      const value = score(page);
      if (value < best) {
        target = page;
        best = value;
      }
    }
  }
  const box = cropped.get(target);
  if (!box) return [target.ref, ...view];
  const clipX = (v: number) => Math.max(box.x, Math.min(box.x + box.width, v));
  const clipY = (v: number) => Math.max(box.y, Math.min(box.y + box.height, v));
  if (rectangle) {
    const x1 = clipX(left),
      y1 = clipY(bottom),
      x2 = clipX(right),
      y2 = clipY(top);
    if (x2 <= x1 || y2 <= y1) return [target.ref, name('Fit')];
    return [target.ref, view[0], x1, y1, x2, y2];
  }
  const result: (PDFObject | number)[] = [target.ref, ...view];
  if (x !== undefined) result[xIndex + 1] = clipX(x);
  if (y !== undefined) result[yIndex + 1] = clipY(y);
  return result;
}

export function bindLinks(
  output: PDFDocument,
  pages: PDFPage[],
  numbers: number[],
  links: ReturnType<typeof sourceLinks>['links'],
  cropped: Map<PDFPage, Box>,
) {
  if (!links.size) return;
  const targets = new Map<number, PDFPage[]>();
  numbers.forEach((number, index) => {
    const copies = targets.get(number);
    if (copies) copies.push(pages[index]);
    else targets.set(number, [pages[index]]);
  });
  pages.forEach((page, index) => {
    const number = numbers[index],
      pageLinks = links.get(number);
    if (!pageLinks) return;
    const annotations = page.node.Annots()!;
    const kept = PDFArray.withContext(output.context);
    annotations.asArray().forEach((value, slot) => {
      const link = pageLinks.get(slot);
      if (!link) {
        kept.push(value);
        return;
      }
      const destinations = targets.get(link.target);
      if (!destinations?.length) return;
      const copy = output.context.lookup(value, PDFDict).clone();
      const dest = output.context.obj(
        destination(link, destinations, link.target === number ? page : undefined, cropped),
      );
      if (link.action) copy.set(actionKey, output.context.obj({ S: 'GoTo', D: dest }));
      else copy.set(destKey, dest);
      copy.set(name('P'), page.ref);
      kept.push(output.context.register(copy));
    });
    page.node.set(annotsKey, kept);
  });
}
