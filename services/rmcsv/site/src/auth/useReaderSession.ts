import { useEffect, useRef, useState } from 'react';
import type { Library } from '../library/types';
import type { Access } from '../protocol/types';
import { isRecord } from '../protocol/types';
import { encodeLoginKey, openGrant, portableIdentity, verifyHead } from '../protocol/crypto';
import { LibraryKeyError, readLibrary, renewAccess } from '../library/library';
import { currentLibrary } from '../library/pending';
import { createPasskey, usePasskey } from './passkey';
import { signIn, signInPasskey, type VerifiedLogin } from './signin';
import {
  browserState,
  type BrowserStore,
  type PairMode,
  type PendingInvite,
  type SavedState,
} from './storage';
import { getGrant, parseInvite, parseJSON, readBytes, relayURL } from '../protocol/transport';

type Phase = 'loading' | 'login' | 'renew' | 'pair' | 'approval' | 'status' | 'library';
type LoginMethod = 'password' | 'portable' | 'passkey';
type SessionView = {
  phase: Phase;
  title: string;
  hint: string;
  code: string;
  library: Library | null;
  setupKey: string;
  configuredRelay: string;
  savedRelay: string;
  message: string;
  retry: boolean;
  busy: boolean;
  canForget: boolean;
};
type Operation = { stop: AbortController; done?: Promise<void> };
type SessionTask = (signal: AbortSignal) => Promise<void>;
type LaunchLink = { invite: string; bookmark: string | null };

const initial: SessionView = {
  phase: 'loading',
  title: '',
  hint: '',
  code: '',
  library: null,
  setupKey: '',
  configuredRelay: '',
  savedRelay: '',
  message: '',
  retry: false,
  busy: true,
  canForget: false,
};

function readLaunchLink(): LaunchLink {
  const params = new URLSearchParams(location.hash.slice(1));
  const invite = params.has('invite') ? location.hash : '';
  const bookmark = params.get('library');
  if (invite || bookmark) history.replaceState(null, '', location.pathname + location.search);
  return { invite, bookmark };
}

async function rememberedAccess(store: BrowserStore): Promise<Access | null> {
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

async function defaultRelay(signal: AbortSignal): Promise<string> {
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

// Each mount owns one identity handle and one cancellable operation. Sensitive
// grants and keys stay in this closure; React receives the verified catalog.
function openSession(publish: (view: SessionView) => void) {
  const lifetime = new AbortController();
  let channel: BroadcastChannel | null = null;
  let invite = '',
    bookmark: string | null = null;
  let openedStore: BrowserStore | undefined,
    access: Access | null = null,
    operation: Operation | null = null;
  function currentStore(): BrowserStore {
    if (!openedStore) throw Error('The reader is signed out.');
    return openedStore;
  }
  let view = initial;
  let disposed = false;
  function update(patch: Partial<SessionView>) {
    if (lifetime.signal.aborted) return;
    view = { ...view, ...patch };
    publish(view);
  }

  function gate(phase: Phase, title: string, hint = '') {
    update({
      phase,
      title,
      hint,
      code: '',
      setupKey: '',
      library: null,
      canForget: Boolean(openedStore?.state.grant),
    });
  }

  function report(error: unknown) {
    if (lifetime.signal.aborted || (error instanceof Error && error.name === 'AbortError')) return;
    if (error instanceof LibraryKeyError && access) {
      gate('renew', 'Sign in again', 'Enter the current credentials for this library to renew access.');
    } else if (!view.library && !['pair', 'approval'].includes(view.phase)) {
      if (access)
        gate('status', 'Library unavailable', 'You are signed in. Try again to reload your notebooks.');
      else if (openedStore?.state.grant)
        gate('status', 'Saved sign-in unavailable', 'Try again or sign out to enter your credentials.');
      else gate('login', 'Sign in');
    }
    const offline = error instanceof TypeError && /fetch|network|load failed/i.test(error.message);
    update({
      message: offline
        ? 'Could not reach the notebook server. Check your connection and try again.'
        : (error instanceof Error && error.message) || 'Could not open the library.',
      retry: true,
    });
  }

  async function run(task: SessionTask, message = '', login = false): Promise<void> {
    if (operation || lifetime.signal.aborted) return;
    const stop = new AbortController();
    const signal = AbortSignal.any([lifetime.signal, stop.signal]);
    const active: Operation = { stop };
    operation = active;
    update({ busy: true, retry: false, message });
    active.done = (async () => {
      try {
        await task(signal);
      } catch (error) {
        if (!signal.aborted) {
          if (login) update({ message: (error instanceof Error && error.message) || 'Could not sign in.' });
          else report(error);
        }
      } finally {
        operation = null;
        update({ busy: false });
      }
    })();
    return active.done;
  }

  // Keep decrypted catalogs usable only through this mounted, still-current browser session.
  const sessionLibraries = new WeakMap<Library, Library>();
  function scopedLibrary(raw: Library): Library {
    const saved = sessionLibraries.get(raw);
    if (saved) return saved;
    function showSaved(signal: AbortSignal) {
      signal.throwIfAborted();
      if (access && view.library) update({ library: scopedLibrary(currentLibrary(access)) });
      channel?.postMessage('library-changed');
    }
    const scoped: Library = {
      ...raw,
      async submitChange(change, file, signal) {
        const life = AbortSignal.any([signal, lifetime.signal]);
        const id = await raw.submitChange(change, file, life, () => currentStore().requireCurrent());
        showSaved(life);
        return id;
      },
      async dismissIssue(id, signal) {
        const life = AbortSignal.any([signal, lifetime.signal]);
        await raw.dismissIssue(id, life, () => currentStore().requireCurrent());
        showSaved(life);
      },
    };
    sessionLibraries.set(raw, scoped);
    return scoped;
  }

  async function showLibrary(signal: AbortSignal, verified?: Library | null) {
    if (!access) return;
    const store = currentStore();
    if (!view.library) gate('status', 'Opening your library');
    update({ message: 'Reading your library…' });
    const library: Library = verified || (await readLibrary(access, signal));
    signal.throwIfAborted();
    if (library.head.sequence !== access.checkpoint.sequence || access.grantFloor) {
      await store.save({ ...store.state, pin: library.head, floor: null });
      signal.throwIfAborted();
      access.checkpoint = library.head;
      delete access.grantFloor;
    }
    await store.requireCurrent();
    signal.throwIfAborted();
    update({
      phase: 'library',
      library: scopedLibrary(library),
      title: '',
      hint: '',
      message: '',
      code: '',
      canForget: true,
      setupKey: store.state.setupKey || '',
      savedRelay: access.url,
    });
  }

  // Keep an open workspace current across tablet publications. Reuse the signed
  // catalog when the tip is unchanged and pause polling while the tab is hidden.
  let lastCheck = 0;
  function checkForChanges() {
    if (
      document.hidden ||
      operation ||
      !access ||
      !view.library ||
      lifetime.signal.aborted ||
      Date.now() - lastCheck < 30000
    )
      return;
    lastCheck = Date.now();
    const stop = new AbortController();
    const signal = AbortSignal.any([stop.signal, lifetime.signal]);
    const active: Operation = { stop };
    operation = active;
    active.done = (async () => {
      try {
        const next = await readLibrary(access!, signal);
        signal.throwIfAborted();
        if (scopedLibrary(next) !== view.library) await showLibrary(signal, next);
      } catch (error) {
        if (!signal.aborted && error instanceof LibraryKeyError) report(error);
      } finally {
        if (operation === active) operation = null;
      }
    })();
  }
  let polling: ReturnType<typeof setInterval> | undefined;
  async function remember(
    { identity, grant, access: approved }: VerifiedLogin,
    signal: AbortSignal,
    setupKey?: string,
  ) {
    const store = currentStore();
    // Renew only after the replacement decrypts a snapshot on the trusted chain.
    signal.throwIfAborted();
    const snapshot: Library | null = access ? await readLibrary(approved, signal) : null;
    signal.throwIfAborted();
    if (snapshot) {
      approved.checkpoint = snapshot.head;
      delete approved.grantFloor;
    }
    const next: SavedState = {
      grant,
      vault: approved.vault,
      pin: approved.checkpoint,
      floor: approved.grantFloor || null,
    };
    if (setupKey) next.setupKey = setupKey;
    try {
      await store.save(next, identity);
    } catch (error) {
      throw Error(
        'Your sign-in was verified, but this browser could not save the session. ' +
          (error instanceof Error ? error.message : ''),
      );
    }
    signal.throwIfAborted();
    access = approved;
    update({ savedRelay: access.url, canForget: true });
    try {
      await showLibrary(signal, snapshot);
    } catch (error) {
      if (!signal.aborted) report(error);
    }
  }

  async function pair(link: PendingInvite, selection: PairMode | null, signal: AbortSignal) {
    const store = currentStore();
    if (store.state.grant && (!access || link.vault !== access.vault || link.url !== relayURL(access.url))) {
      throw Error('This browser is linked to another library. Sign out to switch libraries.');
    }
    const pending = store.state.pending;
    if (pending && pending.secret === link.secret && pending.url === link.url && pending.vault === link.vault)
      link = pending;
    const mode = selection || link.mode;
    if (!mode && !access) {
      await store.save({ ...store.state, pending: link });
      signal.throwIfAborted();
      gate('pair', 'Link your library', 'Choose how you want to sign in to this library.');
      return;
    }
    if (mode && mode !== 'local' && access)
      throw Error('Use a fresh browser to create another saved sign-in.');
    let identity = store.identity,
      loginHash,
      setupKey;
    if (mode === 'passkey') {
      if (link.mode === 'passkey' && link.loginHash) {
        loginHash = link.loginHash;
      } else {
        const result = await createPasskey(link.vault, link.url, signal);
        identity = result.identity;
        loginHash = result.tokenHash;
        link = { ...link, mode, loginHash };
      }
    } else if (mode === 'portable') {
      const result = await portableIdentity(link.seed);
      identity = result.identity;
      loginHash = result.tokenHash;
      link = { ...link, mode, seed: result.seed };
    } else {
      link = { ...link, mode: 'local' };
    }
    signal.throwIfAborted();
    await store.save({ ...store.state, pending: link }, identity);
    signal.throwIfAborted();
    gate('approval', 'Approve this browser', 'Compare the code and approve this browser on your tablet.');
    const grant = await getGrant(
      link,
      identity.pub,
      signal,
      (proof: string) => {
        if (signal.aborted) return;
        const code = String(parseInt(proof.slice(0, 8), 16) % 100000000).padStart(8, '0');
        update({ code: code.slice(0, 4) + ' ' + code.slice(4) });
      },
      loginHash,
    );
    signal.throwIfAborted();
    const approved: Access = await renewAccess(await openGrant(identity, grant, link.vault), access, signal);
    if (relayURL(approved.url) !== link.url)
      throw Error('The signed approval names a different storage server.');
    if (mode === 'portable') {
      if (!link.seed) throw Error('The saved pairing link is missing its sign-in key.');
      setupKey = await encodeLoginKey({
        url: link.url,
        vault: link.vault,
        seed: link.seed,
        sequence: approved.checkpoint.sequence,
        headID: await verifyHead(approved.checkpoint, link.vault),
      });
    }
    await remember({ identity, grant, access: approved }, signal, setupKey);
  }

  async function openStore(signal: AbortSignal): Promise<BrowserStore> {
    if (openedStore) return openedStore;
    const opened = await browserState();
    if (signal.aborted) {
      opened.close();
      signal.throwIfAborted();
    }
    openedStore = opened;
    return opened;
  }

  async function resume(signal: AbortSignal) {
    const store = await openStore(signal);
    access = await rememberedAccess(store);
    signal.throwIfAborted();
    update({ savedRelay: access?.url || '', canForget: Boolean(store.state.grant) });
    if (invite) {
      const fragment = invite;
      invite = '';
      return pair(parseInvite(fragment), null, signal);
    }
    if (store.state.pending) {
      const { pending, ...rest } = store.state;
      if (Date.now() < pending.expires) return pair(pending, null, signal);
      await store.save(rest);
      signal.throwIfAborted();
      if (!access) update({ message: 'That pairing link expired. Open a fresh link from your tablet.' });
    }
    if (
      access &&
      ((bookmark && bookmark !== access.vault) ||
        (view.configuredRelay && view.configuredRelay !== relayURL(access.url)))
    ) {
      gate('status', 'Another account is open', 'Sign out before switching accounts.');
      return;
    }
    bookmark = null;
    if (access) await showLibrary(signal);
    else gate('login', 'Sign in');
  }

  function authenticate(method: LoginMethod, address: string, username = '', password = '') {
    return run(
      async (signal) => {
        const url = relayURL(address.trim());
        // Keep WebAuthn inside the user gesture. Check the durable identity before saving.
        const credential = method === 'passkey' ? await usePasskey(url, signal) : null;
        signal.throwIfAborted();
        const store = await openStore(signal);
        const previous = access || (await rememberedAccess(store));
        signal.throwIfAborted();
        let session: VerifiedLogin;
        if (credential) {
          session = await signInPasskey(credential, url, previous, store.identity.pub, signal);
        } else if (method === 'portable') {
          session = await signIn(url, password.trim(), previous, store.identity.pub, signal);
        } else {
          const { signInWithUsername } = await import('./phrase');
          session = await signInWithUsername(url, username, password, previous, signal);
        }
        await remember(session, signal);
      },
      'Signing in…',
      true,
    );
  }

  function freeze() {
    document.body.hidden = true;
    lifetime.abort();
    access = null;
    view = initial;
    publish(initial);
  }
  function reload() {
    freeze();
    location.reload();
  }
  function onShow(event: PageTransitionEvent) {
    if (event.persisted) reload();
  }
  async function forget() {
    if (lifetime.signal.aborted || !openedStore) return;
    freeze();
    try {
      await openedStore.forget();
      channel?.postMessage('forgotten');
      location.reload();
    } catch {
      if (!disposed) {
        publish({
          ...initial,
          busy: false,
          phase: 'status',
          title: 'Sign-out incomplete',
          hint: 'Reload this page and try signing out again.',
          retry: true,
        });
        document.body.hidden = false;
      }
    }
  }
  return {
    signal: lifetime.signal,
    report,
    forget,
    authenticate,
    setMessage: (message: string) => update({ message }),
    requireCurrent: async () => {
      lifetime.signal.throwIfAborted();
      await currentStore().requireCurrent();
      lifetime.signal.throwIfAborted();
    },
    refresh: () => run(showLibrary),
    selectPairing: (mode: PairMode) =>
      run(async (signal) => {
        const link = currentStore().state.pending;
        if (!link) throw Error('Open a fresh link from your tablet.');
        await pair(link, mode, signal);
      }),
    cancelPairing: async () => {
      if (operation) {
        operation.stop.abort();
        await operation.done;
      }
      return run(async (signal) => {
        const store = currentStore();
        const { pending: _pending, ...rest } = store.state;
        await store.save(rest);
        signal.throwIfAborted();
        await resume(signal);
      });
    },
    finishSetup: () =>
      run(async (signal) => {
        const store = currentStore();
        const { setupKey: _setupKey, ...rest } = store.state;
        await store.save(rest);
        signal.throwIfAborted();
        update({ setupKey: '' });
      }),
    start(launch: LaunchLink) {
      ({ invite, bookmark } = launch);
      channel = typeof BroadcastChannel === 'function' ? new BroadcastChannel('rmcsv-reader') : null;
      document.addEventListener('visibilitychange', checkForChanges);
      window.addEventListener('focus', checkForChanges);
      polling = setInterval(checkForChanges, 60000);
      window.addEventListener('pagehide', freeze);
      window.addEventListener('pageshow', onShow);
      if (channel)
        channel.onmessage = (event) => {
          if (event.data === 'forgotten') reload();
          if (event.data === 'library-changed') {
            lastCheck = 0;
            checkForChanges();
          }
        };
      run(async (signal) => {
        const configuredRelay = await defaultRelay(signal);
        signal.throwIfAborted();
        update({ configuredRelay });
        await resume(signal);
      });
    },
    dispose() {
      disposed = true;
      lifetime.abort();
      channel?.close();
      openedStore?.close();
      clearInterval(polling);
      document.removeEventListener('visibilitychange', checkForChanges);
      window.removeEventListener('focus', checkForChanges);
      window.removeEventListener('pagehide', freeze);
      window.removeEventListener('pageshow', onShow);
    },
  };
}

type SessionController = ReturnType<typeof openSession>;
export type ReaderSession = SessionView &
  Omit<SessionController, 'start' | 'dispose'> & { readyToBrowse: boolean };

export function useReaderSession(): ReaderSession {
  const [view, setView] = useState(initial);
  const [session, setSession] = useState(() => openSession(setView));
  const current = useRef(session);
  const launch = useRef<LaunchLink | null>(null);
  useEffect(() => {
    launch.current ??= readLaunchLink();
    if (current.current.signal.aborted) {
      current.current = openSession(setView);
      setSession(current.current);
    }
    const active = current.current;
    active.start(launch.current);
    return () => active.dispose();
  }, []);
  return { ...session, ...view, readyToBrowse: Boolean(view.library) };
}
