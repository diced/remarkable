import { nativeArtwork } from './nativeInk';
self.onmessage = (event: MessageEvent<{ bytes: Uint8Array; width?: number; height?: number }>) => {
  try {
    const { bytes, width, height } = event.data;
    self.postMessage({ art: nativeArtwork(bytes, width, height) });
  } catch {
    self.postMessage({ error: 'This page could not be rendered within the native scene limits.' });
  }
};
