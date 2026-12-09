import { useEffect, useRef, useState, type FormEvent } from 'react';
import type { ReaderSession } from './useReaderSession';
import { Icon } from '../components/Icon';

type AuthProps = { session: ReaderSession };
type PasswordCredentialConstructor = new (data: { id: string; password: string; name: string }) => Credential;

function Login({ session }: AuthProps) {
  const [visible, setVisible] = useState(false);
  const [address, setAddress] = useState(session.savedRelay || session.configuredRelay);
  const [portableAddress, setPortableAddress] = useState(session.savedRelay || session.configuredRelay);
  const relay = session.configuredRelay || address;
  const hasPasskey = Boolean(window.PublicKeyCredential);

  function submitPassword(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    session.authenticate(
      'password',
      relay,
      String(fields.get('username') ?? ''),
      String(fields.get('password') ?? ''),
    );
  }
  function submitKey(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const field = event.currentTarget.elements.namedItem('password');
    if (!(field instanceof HTMLInputElement)) return;
    const key = field.value;
    field.value = '';
    session.authenticate('portable', portableAddress, '', key);
  }
  return (
    <>
      <form id='phraseForm' method='post' className='sign-form' onSubmit={submitPassword}>
        {!session.configuredRelay && (
          <label id='phraseRelayLabel' className='sign-label'>
            Storage address
            <input
              id='phraseRelay'
              type='url'
              autoComplete='url'
              required
              placeholder='https://notes.example.com'
              value={address}
              onChange={(event) => setAddress(event.target.value)}
            />
          </label>
        )}
        <label className='sign-label' htmlFor='username'>
          Username
        </label>
        <input
          id='username'
          name='username'
          autoComplete='username'
          autoCapitalize='none'
          spellCheck={false}
          required
        />
        <label className='sign-label' htmlFor='phrase'>
          Password
        </label>
        <div className='password-field'>
          <input
            id='phrase'
            name='password'
            type={visible ? 'text' : 'password'}
            autoComplete='current-password'
            autoCapitalize='none'
            spellCheck={false}
            required
          />
          <button
            id='reveal'
            type='button'
            aria-label={visible ? 'Hide password' : 'Show password'}
            onClick={() => setVisible((value) => !value)}
          >
            <Icon name={visible ? 'eye-off' : 'eye'} size={17} />
          </button>
        </div>
        <button type='submit' className='sign-submit' disabled={session.busy}>
          Sign in
        </button>
      </form>
      {session.phase === 'login' && (
        <p id='firstUse' className='sign-note'>
          First time? Run <code>rmcsv-proxy setup</code> on your reMarkable.
        </p>
      )}
      <details id='otherSignIn' className='other-signin'>
        <summary>Other sign-in options</summary>
        <div className='sign-form'>
          {hasPasskey && (
            <section id='passkeyGate'>
              {!session.configuredRelay && (
                <label id='addressLabel' className='sign-label'>
                  Storage address
                  <input
                    id='passRelay'
                    type='url'
                    autoComplete='off'
                    placeholder='https://notes.example.com'
                    value={address}
                    onChange={(event) => setAddress(event.target.value)}
                  />
                </label>
              )}
              <button
                id='passSignIn'
                className='workspace-button'
                type='button'
                disabled={session.busy}
                onClick={() => session.authenticate('passkey', relay)}
              >
                Use a passkey
              </button>
            </section>
          )}
          <details id='passwordDetails'>
            <summary>Use a saved sign-in key</summary>
            <form id='signIn' className='sign-form' method='post' onSubmit={submitKey}>
              <label className='sign-label'>
                Storage address
                <input
                  id='relay'
                  name='username'
                  type='url'
                  autoComplete='username'
                  required
                  value={portableAddress}
                  onChange={(event) => setPortableAddress(event.target.value)}
                />
              </label>
              <label className='sign-label'>
                Sign-in key
                <input
                  id='password'
                  name='password'
                  type='password'
                  autoComplete='current-password'
                  required
                />
              </label>
              <button type='submit' className='workspace-button' disabled={session.busy}>
                Use sign-in key
              </button>
            </form>
          </details>
        </div>
      </details>
    </>
  );
}

function SaveKey({ session }: AuthProps) {
  const input = useRef<HTMLInputElement>(null);
  const PasswordCredential = (window as Window & { PasswordCredential?: PasswordCredentialConstructor })
    .PasswordCredential;
  const [selectKey, setSelectKey] = useState(false);
  useEffect(() => {
    if (selectKey) input.current?.select();
  }, [selectKey]);

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!PasswordCredential) return;
    try {
      await navigator.credentials.store(
        new PasswordCredential({
          id: session.savedRelay,
          password: session.setupKey,
          name: 'rmcsv reader',
        }),
      );
      session.setMessage('Check your password manager for the saved sign-in, then choose Done.');
    } catch {
      session.setMessage(
        'Copy your sign-in key into your password manager and save the storage address as the username.',
      );
    }
  }
  async function copy() {
    try {
      await navigator.clipboard.writeText(session.setupKey);
      session.setMessage(
        'Key copied. Save it in your password manager with the storage address as the username.',
      );
    } catch {
      setSelectKey(true);
      input.current?.select();
      session.setMessage('Copy the selected sign-in key to your password manager.');
    }
  }
  return (
    <section id='setup' className='sign-layout'>
      <div className='sign-form'>
        <h2>Save your sign-in</h2>
        <p className='sign-note'>Save the storage address and key in your password manager.</p>
        <form id='saveForm' className='sign-form' method='post' onSubmit={save}>
          <label className='sign-label'>
            Storage address
            <input id='saveUrl' name='username' autoComplete='username' value={session.savedRelay} readOnly />
          </label>
          <label className='sign-label'>
            Sign-in key
            <input
              id='saveKey'
              name='password'
              ref={input}
              type={selectKey ? 'text' : 'password'}
              autoComplete='new-password'
              value={session.setupKey}
              readOnly
            />
          </label>
          <div className='button-set'>
            {PasswordCredential && typeof navigator.credentials?.store === 'function' && (
              <button id='saveManager' className='workspace-button' type='submit'>
                Save to password manager
              </button>
            )}
            <button id='copyKey' className='workspace-button' type='button' onClick={copy}>
              Copy key
            </button>
            <button
              id='saved'
              className='workspace-button'
              type='button'
              onClick={session.finishSetup}
              disabled={session.busy}
            >
              Done
            </button>
          </div>
        </form>
      </div>
    </section>
  );
}

export function Auth({ session }: AuthProps) {
  const { phase, title, hint } = session;
  useEffect(() => {
    if (title) document.title = title + ' · rmcsv';
  }, [title]);
  if (phase === 'loading') return null;
  if (phase === 'library') return session.setupKey ? <SaveKey session={session} /> : null;
  const pairing = phase === 'pair' || phase === 'approval';
  return (
    <section id='gate' className='sign-layout'>
      <div className='sign-form'>
        <h1 id='gateTitle'>{title}</h1>
        {hint && (
          <p id='hint' className='sign-note'>
            {hint}
          </p>
        )}
        {(phase === 'login' || phase === 'renew') && <Login key={phase} session={session} />}
        {phase === 'pair' && (
          <div id='options' className='button-set'>
            {window.PublicKeyCredential && (
              <button
                id='passCreate'
                className='sign-submit'
                disabled={session.busy}
                onClick={() => session.selectPairing('passkey')}
              >
                Create a passkey
              </button>
            )}
            <button
              id='portable'
              className='workspace-button'
              disabled={session.busy}
              onClick={() => session.selectPairing('portable')}
            >
              Create a sign-in key
            </button>
            <button
              id='local'
              className='workspace-button'
              disabled={session.busy}
              onClick={() => session.selectPairing('local')}
            >
              Only use this browser
            </button>
          </div>
        )}
        {session.code && (
          <output id='code' aria-label='Pairing code'>
            {session.code}
          </output>
        )}
        {pairing && (
          <button id='cancel' className='workspace-button' onClick={session.cancelPairing}>
            Cancel
          </button>
        )}
      </div>
    </section>
  );
}
