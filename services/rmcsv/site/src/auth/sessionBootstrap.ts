import type { BrowserStore } from './storage';
import { openGrant, verifyHead } from '../protocol/crypto';
import { isRecord, type Access } from '../protocol/types';
import { parseJSON, readBytes, relayURL } from '../protocol/transport';
export async function rememberedAccess(store: BrowserStore): Promise<Access | null> {
  const { grant, vault, pin, floor } = store.state;
  if (!grant) return null;
  if (!vault) throw Error('Invalid saved library identity.');
  const access: Access = await openGrant(store.identity, grant, vault);
  if (pin) {
    await verifyHead(pin, vault);
    if (floor) await verifyHead(floor, vault);
    access.checkpoint = pin;
    access.grantFloor = floor || undefined;
  }
  return access;
}

export async function defaultRelay(signal: AbortSignal): Promise<string> {
  try {
    const response = await fetch('./config.json', {
      signal: AbortSignal.any([signal, AbortSignal.timeout(3500)]),
      credentials: 'omit',
      cache: 'no-store',
      redirect: 'error',
      referrerPolicy: 'no-referrer',
    });
    if (response.ok) {
      const config = parseJSON(await readBytes(response, 2048));
      if (isRecord(config)) {
        // The combined server declares its own directory, including reverse-proxy prefixes.
        const address = config.relay === '.' ? new URL('.', response.url).href : config.relay;
        return relayURL(address);
      }
    }
  } catch {
    signal.throwIfAborted();
  }
  return '';
}
