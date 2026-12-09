import { useState, type FormEvent } from 'react';

import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';

import { Icon } from '../components/Icon';

import { PasskeySetup } from './PasskeySetup';
import type { ReaderSession } from './useReaderSession';

type AuthProps = { session: ReaderSession };
export function LoginForm({ session }: AuthProps) {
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
      <form id='phraseForm' method='post' className='grid gap-3' onSubmit={submitPassword}>
        {!session.configuredRelay && (
          <label id='phraseRelayLabel' className='grid gap-1 text-sm' htmlFor='phraseRelay'>
            Storage address
            <Input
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
        <label className='grid gap-1 text-sm' htmlFor='username'>
          Username
        </label>
        <Input
          id='username'
          name='username'
          autoComplete='username'
          autoCapitalize='none'
          spellCheck={false}
          required
        />
        <label className='grid gap-1 text-sm' htmlFor='phrase'>
          Password
        </label>
        <div className='relative [&_input]:pe-11'>
          <Input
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
            className='absolute inset-y-0 end-0 grid w-10 place-items-center text-muted-foreground'
            type='button'
            aria-label={visible ? 'Hide password' : 'Show password'}
            onClick={() => setVisible((value) => !value)}
          >
            <Icon name={visible ? 'eye-off' : 'eye'} size={17} />
          </button>
        </div>
        <div className='flex flex-wrap gap-2'>
          <Button type='submit' disabled={session.busy}>
            Sign in
          </Button>
          {hasPasskey && (
            <Button
              variant='outline'
              id='passSignIn'
              type='button'
              disabled={session.busy}
              onClick={() => session.authenticate('passkey', relay)}
            >
              Use a passkey
            </Button>
          )}
        </div>
      </form>
      <details
        id='otherSignIn'
        className='border-t border-border pt-2 text-xs leading-relaxed text-muted-foreground [&_summary]:mb-2'
      >
        <summary>Other sign-in options</summary>
        <div className='grid gap-3'>
          {hasPasskey && <PasskeySetup />}
          <details id='passwordDetails'>
            <summary>Use a saved sign-in key</summary>
            <form id='signIn' className='grid gap-3' method='post' onSubmit={submitKey}>
              <label className='grid gap-1 text-sm' htmlFor='relay'>
                Storage address
                <Input
                  id='relay'
                  name='username'
                  type='url'
                  autoComplete='username'
                  required
                  value={portableAddress}
                  onChange={(event) => setPortableAddress(event.target.value)}
                />
              </label>
              <label className='grid gap-1 text-sm' htmlFor='password'>
                Sign-in key
                <Input
                  id='password'
                  name='password'
                  type='password'
                  autoComplete='current-password'
                  required
                />
              </label>
              <Button variant='outline' type='submit' disabled={session.busy}>
                Use sign-in key
              </Button>
            </form>
          </details>
        </div>
      </details>
    </>
  );
}
