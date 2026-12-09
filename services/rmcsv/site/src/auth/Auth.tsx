import { useEffect } from 'react';

import { Button } from '@/components/ui/button';

import { LoginForm } from './LoginForm';
import { SaveSignInKey } from './SaveSignInKey';
import type { ReaderSession } from './useReaderSession';

type AuthProps = { session: ReaderSession };
export function Auth({ session }: AuthProps) {
  const { phase, title, hint } = session;
  useEffect(() => {
    if (title) document.title = title + ' · rmcsv';
  }, [title]);
  if (phase === 'loading') return null;
  if (phase === 'library') return session.setupKey ? <SaveSignInKey session={session} /> : null;
  const pairing = phase === 'pair' || phase === 'approval';
  return (
    <section id='gate' className='mx-auto my-6 max-w-[23rem] px-(--page-gutter)'>
      <div className='grid gap-3'>
        <h1 className='text-2xl font-semibold tracking-tight' id='gateTitle'>
          {title}
        </h1>
        {hint && (
          <p id='hint' className='text-xs leading-relaxed text-muted-foreground'>
            {hint}
          </p>
        )}
        {(phase === 'login' || phase === 'renew') && <LoginForm key={phase} session={session} />}
        {phase === 'pair' && (
          <div id='options' className='flex flex-wrap gap-2'>
            {window.PublicKeyCredential && (
              <Button
                id='passCreate'
                disabled={session.busy}
                onClick={() => session.selectPairing('passkey')}
              >
                Create a passkey
              </Button>
            )}
            <Button
              variant='outline'
              id='portable'
              disabled={session.busy}
              onClick={() => session.selectPairing('portable')}
            >
              Create a sign-in key
            </Button>
            <Button
              variant='outline'
              id='local'
              disabled={session.busy}
              onClick={() => session.selectPairing('local')}
            >
              Only use this browser
            </Button>
          </div>
        )}
        {session.code && (
          <output className='text-3xl tracking-widest' id='code' aria-label='Pairing code'>
            {session.code}
          </output>
        )}
        {pairing && (
          <Button variant='outline' id='cancel' onClick={session.cancelPairing}>
            Cancel
          </Button>
        )}
      </div>
    </section>
  );
}
