import { useState, useRef, useEffect, type FormEvent } from 'react';

import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';

import type { ReaderSession } from './useReaderSession';

type AuthProps = { session: ReaderSession };
type PasswordCredentialConstructor = new (data: { id: string; password: string; name: string }) => Credential;

export function SaveSignInKey({ session }: AuthProps) {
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
    <section id='setup' className='mx-auto my-6 max-w-[23rem] px-(--page-gutter)'>
      <div className='grid gap-3'>
        <h2 className='text-lg font-semibold'>Save your sign-in</h2>
        <p className='text-xs leading-relaxed text-muted-foreground'>
          Save the storage address and key in your password manager.
        </p>
        <form id='saveForm' className='grid gap-3' method='post' onSubmit={save}>
          <label className='grid gap-1 text-sm' htmlFor='saveUrl'>
            Storage address
            <Input id='saveUrl' name='username' autoComplete='username' value={session.savedRelay} readOnly />
          </label>
          <label className='grid gap-1 text-sm' htmlFor='saveKey'>
            Sign-in key
            <Input
              id='saveKey'
              name='password'
              ref={input}
              type={selectKey ? 'text' : 'password'}
              autoComplete='new-password'
              value={session.setupKey}
              readOnly
            />
          </label>
          <div className='flex flex-wrap gap-2'>
            {PasswordCredential && typeof navigator.credentials?.store === 'function' && (
              <Button variant='outline' id='saveManager' type='submit'>
                Save to password manager
              </Button>
            )}
            <Button variant='outline' id='copyKey' type='button' onClick={copy}>
              Copy key
            </Button>
            <Button
              variant='outline'
              id='saved'
              type='button'
              onClick={session.finishSetup}
              disabled={session.busy}
            >
              Done
            </Button>
          </div>
        </form>
      </div>
    </section>
  );
}
