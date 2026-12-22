import { createCanvas, loadImage, type Canvas } from '@napi-rs/canvas';
import { readFile } from 'node:fs/promises';
import { getDocument, type PDFDocumentProxy } from 'pdfjs-dist/legacy/build/pdf.mjs';
import { isRecord } from '../src/protocol/types';
import { DocumentTemplates } from '../src/render/templates';
import { documentPages } from '../src/viewer/pages';
import { paintCaptures, sceneArtwork } from './scene';

type Files = Map<string, Uint8Array<ArrayBuffer>>;
type Request = { id: string; pages: number[]; data: Files };
const pointsPerUnit = 0.317180616;
const utf8 = new TextDecoder('utf-8', { fatal: true });

// PDF.js may request only standard fonts and character maps distributed with
// this package. Do not let a document supply a URL or a filesystem path.
class PDFAssets {
  async fetch({ kind, filename }: { kind: string; filename: string }) {
    const directory = kind === 'cMapUrl' ? 'cmaps' : kind === 'standardFontDataUrl' ? 'standard_fonts' : '';
    if (!directory || !/^[a-zA-Z0-9_-]+\.(bcmap|ttf|pfb)$/.test(filename)) throw Error();
    const file = new URL(directory + '/' + filename, import.meta.resolve('pdfjs-dist/package.json'));
    return new Uint8Array(await readFile(file));
  }
}

function getPDF(bytes: Uint8Array<ArrayBuffer>) {
  const options = {
    data: bytes,
    BinaryDataFactory: PDFAssets,
    useSystemFonts: false,
    disableFontFace: true,
    useWorkerFetch: false,
    enableXfa: false,
    isEvalSupported: false,
    useWasm: false,
    disableAutoFetch: true,
    disableStream: true,
    disableRange: true,
    isOffscreenCanvasSupported: false,
    isImageDecoderSupported: false,
    maxImageSize: 16_000_000,
    canvasMaxAreaInBytes: 64_000_000,
    verbosity: 0,
  };
  return getDocument(options);
}

function json(bytes: Uint8Array | undefined, limit: number) {
  if (!bytes || bytes.length > limit) throw Error();
  const value: unknown = JSON.parse(utf8.decode(bytes));
  if (!isRecord(value)) throw Error();
  return value;
}

function size(value: unknown, fallback: number) {
  return typeof value === 'number' && value > 0 && value <= 100_000 ? value : fallback;
}

function surface(width: number, height: number) {
  if (!(width > 0 && height > 0 && width <= 100_000 && height <= 100_000)) throw Error();
  const scale = Math.min(1440 / width, 8192 / height, Math.sqrt(8_000_000 / (width * height)));
  return createCanvas(Math.max(1, Math.floor(width * scale)), Math.max(1, Math.floor(height * scale)));
}

function jpeg(canvas: Canvas) {
  for (const quality of [85, 65, 45]) {
    const encoded = canvas.encodeSync('jpeg', quality);
    if (encoded.length <= 1 << 20) return encoded.toString('base64');
  }
  throw Error();
}

async function paint({ id, data, pages }: Request, pdf?: PDFDocumentProxy) {
  const content = json(data.get(id + '.content'), 16 << 20);
  const paths = [...data.keys()];
  const templateBytes = data.get(id + '.pagedata');
  if (templateBytes && templateBytes.length > 2 << 20) throw Error();
  const templates = utf8.decode(templateBytes).split(/\r?\n/, 20_000);
  const sheets = documentPages(content, id, paths, pdf?.numPages, templates);
  if (pages.some((number) => number > sheets.length)) throw Error();
  const patterns = new DocumentTemplates(paths, async (path) => json(data.get(path), 1 << 20));
  const signal = new AbortController().signal;
  const images: string[] = [];
  const warnings = new Set<string>();
  const orientation = content.orientation;
  const landscape = (isRecord(orientation) ? orientation.value : orientation) === 'landscape';
  for (const number of pages) {
    const page = sheets[number - 1];
    if (page.sourcePage !== null && (!pdf || page.sourcePage < 0 || page.sourcePage >= pdf.numPages))
      throw Error();
    const source = page.sourcePage === null ? null : await pdf!.getPage(page.sourcePage + 1);
    const view = source?.getViewport({ scale: 1 });
    const width = view
      ? view.width / pointsPerUnit
      : size(content.customZoomPageWidth, landscape ? 1872 : 1404);
    const height = view
      ? view.height / pointsPerUnit
      : size(content.customZoomPageHeight, landscape ? 1404 : 1872);
    const scene = page.scene
      ? await sceneArtwork(data.get(page.scene)!, width, height, source !== null)
      : null;
    for (const warning of scene?.warnings ?? []) warnings.add(warning);
    const w = scene?.width ?? width,
      h = scene?.height ?? height;
    const canvas = surface(w, h);
    const ctx = canvas.getContext('2d');
    ctx.fillStyle = 'white';
    ctx.fillRect(0, 0, canvas.width, canvas.height);
    if (source && scene?.documentVisible !== false) {
      const scale = canvas.width / w;
      await source.render({
        canvas: canvas as unknown as HTMLCanvasElement,
        viewport: source.getViewport({ scale: scale / pointsPerUnit }),
        transform: [1, 0, 0, 1, (scene?.offsetX ?? 0) * scale, (scene?.offsetY ?? 0) * scale],
      }).promise;
      source.cleanup();
    }
    let pattern = '';
    if (
      !source &&
      scene?.backgroundVisible !== false &&
      page.template &&
      page.template.toLowerCase() !== 'blank'
    ) {
      try {
        pattern = await patterns.render(page.template, w, h, signal);
      } catch {
        warnings.add('The page template could not be rendered.');
      }
    }
    // The SVG is constructed by the reader from checked paths and escaped
    // text. Never pass a raw file, a URL or a user-provided path to loadImage.
    async function layer(art: string) {
      const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="${canvas.width}" height="${canvas.height}" viewBox="0 0 ${w} ${h}">${art}</svg>`;
      const image = await loadImage(Buffer.from(svg));
      ctx.drawImage(image, 0, 0);
    }
    if (pattern) await layer(pattern);
    if (scene) {
      await paintCaptures(
        ctx,
        scene,
        (name) => {
          const matches = paths.filter((path) => path.startsWith(id + '/') && path.endsWith('/' + name));
          const local = matches.filter((path) => path.startsWith(id + '/' + page.id + '/'));
          const group = local.length ? local : matches;
          return group.length === 1 ? data.get(group[0]) : undefined;
        },
        warnings,
      );
      await layer(scene.drawing);
    }
    images.push(jpeg(canvas));
  }
  return { count: sheets.length, images, warnings: [...warnings] };
}

export async function render(request: Request) {
  const bytes = request.data.get(request.id + '.pdf');
  const task = bytes && getPDF(bytes);
  try {
    return await paint(request, await task?.promise);
  } finally {
    await task?.destroy();
  }
}
