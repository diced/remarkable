import { scrypt } from '@noble/hashes/scrypt.js';
import { passwordParameters } from './password';

self.onmessage = ({ data }: MessageEvent<{ password: Uint8Array; binding: Uint8Array }>) => {
  try {
    const key = scrypt(data.password, data.binding, passwordParameters);
    self.postMessage(key, { transfer: [key.buffer] });
  } catch {
    self.postMessage(null);
  } finally {
    data.password.fill(0);
  }
};
