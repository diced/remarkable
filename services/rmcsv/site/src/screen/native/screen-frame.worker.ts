import { decodeScreen } from './screenFrame';
import type { DecodeRequest } from './screenProtocol';

self.onmessage = (event: MessageEvent<DecodeRequest>) => {
  try {
    const screen = decodeScreen(event.data);
    self.postMessage(screen, { transfer: screen.tiles.map((tile) => tile.pixels.buffer) });
  } catch (error) {
    self.postMessage({
      error: error instanceof Error ? error.message : 'Could not decode the tablet screen.',
    });
  }
};
