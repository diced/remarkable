import { rememberedAccess, defaultRelay } from './sessionBootstrap';
import { waitForSignal } from '../lib/waitForSignal';
import type { Library } from '../library/types';
import { isRecord, type Access } from '../protocol/types';
import { openGrant } from '../protocol/crypto';
import { LibraryKeyError, readLibrary, releaseDocumentCache, renewAccess } from '../library/library';
import { currentLibrary, signedLibrary } from '../library/pending';
import {
  checkShareUpdate,
  prepareShare,
  readConnection,
  shareableDocuments,
  type ShareRequest,
} from './chatGPT';
import { createPasskey, usePasskey } from './passkey';
import { signInPasskey, type VerifiedLogin } from './signin';
import {
  BrowserChangedError,
  browserState,
  type BrowserStore,
  type PairMode,
  type PendingInvite,
  type SavedState,
} from './storage';
import { fetchRelay, getGrant, parseInvite, parseJSON, readBytes, relayURL } from '../protocol/transport';

type Phase = 'loading' | 'login' | 'renew' | 'pair' | 'approval' | 'status' | 'library';
type LoginMethod = 'password' | 'passkey';
export type SessionView = {
  phase: Phase;
  title: string;
  hint: string;
  code: string;
  library: Library | null;
  configuredRelay: string;
  savedRelay: string;
  message: string;
  retry: false | 'refresh' | 'reload';
  busy: boolean;
  canForget: boolean;
};
type Operation = { stop: AbortController; background: boolean; done?: Promise<void> };
type SessionTask = (signal: AbortSignal) => Promise<void>;
export type LaunchLink = { invite: string; bookmark: string | null };

export const initial: SessionView = {
  phase: 'loading',
  title: '',
  hint: '',
  code: '',
  library: null,
  configuredRelay: '',
  savedRelay: '',
  message: '',
  retry: false,
  busy: true,
  canForget: false,
};

export function readLaunchLink(): LaunchLink {
  const params = new URLSearchParams(location.hash.slice(1));
  const invite = params.has('invite') ? location.hash : '';
  const bookmark = params.get('library');
  if (invite || bookmark) history.replaceState(null, '', location.pathname + location.search);
  return { invite, bookmark };
}

// Each mount owns one identity handle and one cancellable operation. Sensitive
// grants and keys stay in this closure; React receives the verified catalog.
export function openSession(publish: (view: SessionView) => void) {
  const lifetime = new AbortController();
  let channel: BroadcastChannel | null = null;
  let invite = '',
    bookmark: string | null = null;
  let openedStore: BrowserStore | undefined,
    access: Access | null = null,
    operation: Operation | null = null;
  function replaceAccess(next: Access | null) {
    if (access && access !== next) releaseDocumentCache(access);
    access = next;
  }
  lifetime.signal.addEventListener('abort', () => replaceAccess(null), { once: true });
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
      library: null,
      canForget: Boolean(openedStore?.state.grant),
    });
  }

  function report(error: unknown, retry: 'reload' | 'refresh' = 'reload') {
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
      retry: view.library ? retry : 'reload',
    });
  }

  async function run(task: SessionTask, message = '', mode: 'foreground' | 'login' | 'poll' = 'foreground') {
    while (operation?.background && mode !== 'poll') {
      // Focus can start a poll just before a click. Show its progress and
      // report its result to a user who explicitly requested a refresh.
      operation.background = false;
      update({ busy: true, retry: false, message: 'Reading your library…' });
      await operation.done;
      if (task === showLibrary) return;
    }
    if (operation || lifetime.signal.aborted) return;
    const stop = new AbortController();
    const signal = AbortSignal.any([lifetime.signal, stop.signal]);
    const active: Operation = { stop, background: mode === 'poll' };
    operation = active;
    if (!active.background) update({ busy: true, retry: false, message });
    active.done = (async () => {
      try {
        await task(signal);
      } catch (error) {
        if (!signal.aborted) {
          if (mode === 'login')
            update({ message: (error instanceof Error && error.message) || 'Could not sign in.' });
          else if (
            !active.background ||
            error instanceof LibraryKeyError ||
            error instanceof BrowserChangedError
          )
            report(error, task === showLibrary ? 'refresh' : 'reload');
        }
      } finally {
        operation = null;
        if (!active.background) update({ busy: false });
        if (checkQueued) checkForChanges();
      }
    })();
    return active.done;
  }

  // Keep decrypted catalogs usable only through this mounted, still-current browser session.
  const sessionLibraries = new WeakMap<Library, Library>();
  function scopedLibrary(raw: Library): Library {
    const saved = sessionLibraries.get(raw);
    if (saved) return saved;
    const owner = access;
    async function authorizeChange() {
      await currentStore().requireCurrent();
      if (owner !== access || !view.library) throw Error('This library is no longer open.');
    }
    function showSaved(signal: AbortSignal) {
      signal.throwIfAborted();
      if (access && view.library) update({ library: scopedLibrary(currentLibrary(access)) });
      channel?.postMessage('library-changed');
    }
    const scoped: Library = {
      ...raw,
      async submitChange(change, file, signal) {
        const life = AbortSignal.any([signal, lifetime.signal]);
        // Cancel the UI immediately even when a previous read still owns the queue.
        const id = await waitForSignal(raw.submitChange(change, file, life, authorizeChange), life);
        showSaved(life);
        return id;
      },
      async dismissIssue(id, signal) {
        const life = AbortSignal.any([signal, lifetime.signal]);
        await raw.dismissIssue(id, life, authorizeChange);
        showSaved(life);
      },
    };
    sessionLibraries.set(raw, scoped);
    return scoped;
  }

  let lastCheck = 0;
  let checkQueued = false;
  let openingLibrary = false;
  async function showLibrary(signal: AbortSignal, verified?: Library | null) {
    if (!access) return;
    const store = currentStore();
    if (!view.library) {
      openingLibrary = true;
      gate('status', 'Opening your library');
    }
    if (!operation?.background) update({ message: 'Reading your library…' });
    lastCheck = Date.now();
    checkQueued = false;
    for (let attempt = 0; ; attempt++) {
      try {
        const library = verified ?? (await readLibrary(access, signal, store.saveCheckpoint));
        signal.throwIfAborted();
        if (operation?.background && view.retry !== 'refresh' && scopedLibrary(library) === view.library)
          return;
        await store.requireCurrent();
        break;
      } catch (error) {
        // A slower response may predate a newer revision saved in another tab.
        // Retry once without ever replacing a different browser session.
        if (attempt || verified || !(error instanceof BrowserChangedError && error.canRefresh)) throw error;
        signal.throwIfAborted();
      }
    }
    signal.throwIfAborted();
    openingLibrary = false;
    // A queued edit may have completed during the final session check.
    const latest = scopedLibrary(currentLibrary(access));
    if (operation?.background) {
      update({ library: latest, ...(view.retry === 'refresh' && { message: '', retry: false }) });
      return;
    }
    update({
      phase: 'library',
      library: latest,
      title: '',
      hint: '',
      message: '',
      code: '',
      canForget: true,
      savedRelay: access.url,
    });
  }

  // Keep an open workspace current across tablet publications. Reuse the signed
  // catalog when the tip is unchanged and pause polling while the tab is hidden.
  function checkForChanges() {
    if (document.hidden || operation || !access || lifetime.signal.aborted) return;
    if (!view.library) {
      if (checkQueued && openingLibrary && view.phase === 'status' && view.retry) void run(showLibrary);
      return;
    }
    const elapsed = Date.now() - lastCheck;
    if (!checkQueued && elapsed >= 0 && elapsed < 30_000) return;
    void run(showLibrary, '', 'poll');
  }
  function requestCheck() {
    if (!access || (!view.library && !openingLibrary) || lifetime.signal.aborted) return;
    // Retain a single follow-up when the tab is hidden or a read is already running.
    checkQueued = true;
    checkForChanges();
  }
  let polling: ReturnType<typeof setInterval> | undefined;
  async function remember({ identity, grant, access: approved }: VerifiedLogin, signal: AbortSignal) {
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
    try {
      await store.save(next, identity);
    } catch (error) {
      throw Error(
        'Your sign-in was verified, but this browser could not save the session. ' +
          (error instanceof Error ? error.message : ''),
      );
    }
    signal.throwIfAborted();
    replaceAccess(approved);
    update({ savedRelay: approved.url, canForget: true });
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
      loginHash;
    if (mode === 'passkey') {
      if (link.mode === 'passkey' && link.loginHash) {
        loginHash = link.loginHash;
      } else {
        const result = await createPasskey(link.vault, link.url, signal);
        identity = result.identity;
        loginHash = result.tokenHash;
        link = { ...link, mode, loginHash };
      }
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
    await remember({ identity, grant, access: approved }, signal);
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
    const remembered = await rememberedAccess(store);
    signal.throwIfAborted();
    replaceAccess(remembered);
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
        } else {
          const { signInWithUsername } = await import('./phrase');
          session = await signInWithUsername(url, username, password, previous, signal);
        }
        await remember(session, signal);
      },
      'Signing in…',
      'login',
    );
  }

  function freeze() {
    document.body.hidden = true;
    lifetime.abort();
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

  // Only the combined site may send its library credential to these routes.
  // An explicit remote relay URL must never authorize the site hosting the UI.
  const requests = new URLSearchParams(location.search).getAll('connect_chatgpt');
  const request = requests.length === 1 && /^[a-f0-9]{64}$/.test(requests[0]) ? requests[0] : '';
  function localLibrary() {
    return access &&
      view.library &&
      view.configuredRelay === location.origin &&
      relayURL(access.url) === location.origin
      ? access
      : null;
  }
  function chatGPTDocuments(library: Library): Library['docs'] {
    const owner = localLibrary();
    return owner && library === view.library
      ? shareableDocuments(signedLibrary(owner).docs, library.docs)
      : new Map();
  }
  async function chatGPTConnection(method: 'GET' | 'DELETE') {
    const owner = localLibrary();
    if (!owner && method === 'GET') return null;
    if (!owner) throw Error('This library is no longer open.');
    await currentStore().requireCurrent();
    if (owner !== localLibrary()) throw Error('This library is no longer open.');
    const response = await fetchRelay(
      '/mcp/connection?vault=' + owner.vault,
      owner.readToken,
      { method },
      lifetime.signal,
    );
    if (method === 'DELETE') {
      if (response.status !== 204) throw Error('Could not disconnect ChatGPT.');
      return null;
    }
    if (response.status === 404) return null;
    if (!response.ok) throw Error('Could not check the ChatGPT connection.');
    return readConnection(parseJSON(await readBytes(response, 1024)));
  }
  async function saveChatGPT(share: ShareRequest, cancel: AbortSignal) {
    const signal = AbortSignal.any([lifetime.signal, cancel]);
    const approving = 'days' in share.grant;
    const owner = localLibrary();
    if (!owner || (approving && !request))
      throw Error('Start the connection from ChatGPT using this library’s own server.');
    async function checkCurrent() {
      await currentStore().requireCurrent();
      signal.throwIfAborted();
      if (!owner || owner !== localLibrary()) throw Error('This library is no longer open.');
      if (share.library !== view.library || share.library !== scopedLibrary(currentLibrary(owner)))
        throw Error('The library changed. Review your selection and try again.');
    }
    await checkCurrent();
    const recheck = 'connection' in share.grant && share.grant.all && share.grant.canRecheck;
    const docs = share.grant.mode === 'create' || recheck ? new Map() : chatGPTDocuments(share.library);
    const body = await prepareShare(owner, docs, share, signal);
    if (!approving) {
      await checkCurrent();
      share.progress(recheck ? 'Requesting a recheck…' : 'Updating the shared catalog…', true);
      const response = await fetchRelay(
        '/mcp/connection?vault=' + owner.vault,
        owner.readToken,
        { method: 'PUT', body: JSON.stringify(body) },
        signal,
      );
      checkShareUpdate(response.status, recheck);
      return;
    }
    const { mcpIdentity } = await import('../protocol/mcp');
    const { pub: recipient } = await mcpIdentity(owner);
    await checkCurrent();
    share.progress('Connecting ChatGPT…', true);
    // Return the short-lived OAuth request cookie only on explicit approval.
    const response = await fetch('/mcp/approve', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { Authorization: 'Bearer ' + owner.readToken, 'Content-Type': 'application/json' },
      body: JSON.stringify({ request, vault: owner.vault, recipient, ...body }),
      signal: AbortSignal.any([signal, AbortSignal.timeout(45_000)]),
      redirect: 'error',
      referrerPolicy: 'no-referrer',
      cache: 'no-store',
    });
    if (!response.ok) {
      const result = await readBytes(response, 1024)
        .then(parseJSON)
        .catch(() => null);
      const reason = isRecord(result) ? result.error : null;
      if (reason === 'scope_changed')
        throw Error(
          'ChatGPT requested the old PDF-only permission. Refresh the rmcsv tools in ChatGPT and reconnect. If it still asks for PDF access, recreate the custom app with the same MCP URL.',
        );
      if (reason === 'browser_required' || reason === 'request_expired')
        throw Error(
          'The connection link expired or its cookie is missing. Start again in ChatGPT and approve in the same browser within 10 minutes.',
        );
      if (reason === 'invalid_share')
        throw Error('The server could not open this share. Reload the reader and check your selections.');
      if (response.status === 403)
        throw Error(
          'The server could not verify this sign-in. Sign in again on the rmcsv server used by ChatGPT.',
        );
      if (response.status === 413)
        throw Error('The upload is too large. Choose fewer pages or use automatic access to all documents.');
      if (response.status === 429) throw Error('The server is busy. Wait a moment and try again.');
      throw Error(
        'ChatGPT connection failed (HTTP ' +
          response.status +
          '). Check that the server and reader are up to date.',
      );
    }
    const result = parseJSON(await readBytes(response, 16 << 10));
    const callback = 'https://chatgpt.com/connector_platform_oauth_redirect';
    if (
      !isRecord(result) ||
      typeof result.redirect !== 'string' ||
      !result.redirect.startsWith(callback + '?') ||
      result.redirect.includes('#')
    )
      throw Error('Invalid ChatGPT callback.');
    signal.throwIfAborted();
    location.replace(result.redirect);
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
          retry: 'reload',
        });
        document.body.hidden = false;
      }
    }
  }
  return {
    signal: lifetime.signal,
    forget,
    authenticate,
    connectingChatGPT: Boolean(request),
    chatGPTDocuments,
    saveChatGPT,
    chatGPTConnection,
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
    start(launch: LaunchLink) {
      ({ invite, bookmark } = launch);
      channel = typeof BroadcastChannel === 'function' ? new BroadcastChannel('rmcsv-reader') : null;
      document.addEventListener('visibilitychange', checkForChanges);
      window.addEventListener('focus', checkForChanges);
      window.addEventListener('online', requestCheck);
      polling = setInterval(checkForChanges, 60000);
      window.addEventListener('pagehide', freeze);
      window.addEventListener('pageshow', onShow);
      if (channel)
        channel.onmessage = (event) => {
          if (event.data === 'forgotten') reload();
          if (event.data === 'library-changed') requestCheck();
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
      window.removeEventListener('online', requestCheck);
      window.removeEventListener('pagehide', freeze);
      window.removeEventListener('pageshow', onShow);
    },
  };
}
