export const maxPixels = 8 * 1024 * 1024;
export const maxFrame = 2 * maxPixels + 256 * 1024;

export function checkSize(width: number, height: number) {
  if (!width || !height || width > 8192 || height > 8192 || width * height > maxPixels)
    throw new Error('The tablet reported an unsupported display size.');
}

export type ScreenTile = {
  x: number;
  y: number;
  width: number;
  height: number;
  pixels: Uint8ClampedArray<ArrayBuffer>;
};
export type DecodedScreen = { width: number; height: number; tiles: ScreenTile[] };
export type DecodeRequest = { frame: ArrayBuffer; width: number; height: number };
export type DecodeReply = DecodedScreen | { error: string };
