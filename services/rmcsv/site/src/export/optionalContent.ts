import { PDFArray, PDFDict, PDFName, PDFRef, PDFStream } from 'pdf-lib';
import type { PDFDocument, PDFObject, PDFObjectCopier } from 'pdf-lib';

const name = PDFName.of;

// Copying a page preserves its layer references but loses the catalog's
// default visibility. Never deep-copy the source catalog. It can include
// layers, page references and metadata unrelated to the selected sheets.
export function copyOptionalContent(
  input: PDFDocument,
  output: PDFDocument,
  sourceNumbers: number[],
  copier: PDFObjectCopier,
  annotations?: ReadonlySet<PDFDict>,
) {
  if (!sourceNumbers.length) return;
  const key = name('OCProperties');
  const properties = input.catalog.lookup(key);
  if (!(properties instanceof PDFDict)) return;
  const groups = properties.lookup(name('OCGs'));
  const defaults = properties.lookup(name('D'));
  if (!(groups instanceof PDFArray) || !(defaults instanceof PDFDict)) return;

  // Follow only resources and annotations already copied into this output,
  // including groups referenced by a nested Form or membership dictionary.
  const selected = new Set<PDFRef>();
  const seen = new Set<PDFObject>();
  const pending: (PDFObject | undefined)[] = annotations ? [...annotations] : [];
  for (const number of new Set(sourceNumbers)) {
    const page = input.getPage(number - 1).node;
    pending.push(page.Resources());
  }
  while (pending.length) {
    const entry = pending.pop();
    const value = input.context.lookup(entry);
    if (!value || seen.has(value)) continue;
    seen.add(value);
    if (value instanceof PDFStream) pending.push(value.dict);
    else if (value instanceof PDFArray) {
      for (const member of value.asArray()) pending.push(member);
    } else if (value instanceof PDFDict) {
      const type = value.lookup(PDFName.Type);
      if (type === name('Page') || type === name('Pages') || type === name('Catalog')) continue;
      if (type === name('OCG') && entry instanceof PDFRef) selected.add(entry);
      else for (const member of value.values()) pending.push(member);
    }
  }
  const references = new Map<PDFObject, PDFRef>();
  for (const group of groups.asArray()) {
    if (group instanceof PDFRef && selected.has(group)) references.set(group, copier.copy(group));
  }
  if (!references.size) return;
  const list = (refs?: PDFObject) =>
    refs instanceof PDFArray ? refs.asArray().flatMap((ref) => references.get(ref) ?? []) : [];
  const layers = [...references.values()];
  // Merged sources can have opposite base states. Express each source's
  // effective defaults as exceptions to a single, initially visible catalog.
  const hidden = new Set(defaults.lookup(name('BaseState')) === name('OFF') ? layers : []);
  for (const ref of list(defaults.lookup(name('ON')))) hidden.delete(ref);
  for (const ref of list(defaults.lookup(name('OFF')))) hidden.add(ref);
  let merged = output.catalog.lookupMaybe(key, PDFDict);
  if (!merged) {
    merged = output.context.obj({
      OCGs: [],
      D: { BaseState: 'ON', OFF: [], Order: [], Locked: [], RBGroups: [], AS: [] },
    });
    output.catalog.set(key, merged);
  }
  const config = merged.lookup(name('D'), PDFDict);
  const all = merged.lookup(name('OCGs'), PDFArray);
  const order = config.lookup(name('Order'), PDFArray);
  const off = config.lookup(name('OFF'), PDFArray);
  const locked = config.lookup(name('Locked'), PDFArray);
  for (const ref of layers) {
    all.push(ref);
    order.push(ref);
    if (hidden.has(ref)) off.push(ref);
  }
  for (const ref of list(defaults.lookup(name('Locked')))) locked.push(ref);

  // Radio groups keep layer switches mutually exclusive within each source.
  const radio = defaults.lookup(name('RBGroups'));
  if (radio instanceof PDFArray) {
    const target = config.lookup(name('RBGroups'), PDFArray);
    for (let i = 0; i < radio.size(); i++) {
      const members = list(radio.lookup(i));
      if (members.length > 1) target.push(output.context.obj(members));
    }
  }

  // Some viewers apply /Usage visibility only for events listed in /AS.
  // Restrict each rule to this source even if it applied to all its groups.
  const usage = defaults.lookup(name('AS'));
  const events = config.lookup(name('AS'), PDFArray);
  if (usage instanceof PDFArray) {
    for (let i = 0; i < usage.size(); i++) {
      const rule = usage.lookup(i);
      if (!(rule instanceof PDFDict)) continue;
      const event = rule.lookup(name('Event'));
      const categories = rule.lookup(name('Category'));
      if (!(event instanceof PDFName) || !(categories instanceof PDFArray)) continue;
      const category = categories.asArray().filter((value) => value instanceof PDFName);
      const targets = rule.has(name('OCGs')) ? list(rule.lookup(name('OCGs'))) : layers;
      if (category.length && targets.length)
        events.push(output.context.obj({ Event: event, Category: category, OCGs: targets }));
    }
  }
}
