import { nativeArtwork } from './nativeInk';
self.onmessage = async (
  event: MessageEvent<{ bytes: Uint8Array; width?: number; height?: number; sourcePage?: boolean }>,
) => {
  try {
    const { bytes, width, height, sourcePage } = event.data;
    self.postMessage({ art: await nativeArtwork(bytes, width, height, sourcePage) });
  } catch {
    self.postMessage({ error: 'This page could not be rendered within the native scene limits.' });
  }
};
