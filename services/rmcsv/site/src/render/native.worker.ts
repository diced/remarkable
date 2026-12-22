import { nativeArtwork } from './nativeInk';
self.onmessage = async (
  event: MessageEvent<{
    bytes: Uint8Array;
    width?: number;
    height?: number;
    sourcePage?: boolean;
    landscape?: boolean;
  }>,
) => {
  const { bytes, width, height, sourcePage, landscape } = event.data;
  try {
    self.postMessage({ art: await nativeArtwork(bytes, width, height, sourcePage, landscape) });
  } catch {
    self.postMessage({ error: 'This page could not be rendered within the native scene limits.' });
  } finally {
    bytes.fill(0);
  }
};
