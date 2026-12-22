import { lazy, Suspense } from 'react';
import { Button } from '@/components/ui/button';

import { LoginForm } from './LoginForm';
import type { ReaderSession } from './useReaderSession';

const ChatGPTSharing = lazy(() => import('./ChatGPTSharing'));

type AuthProps = { session: ReaderSession };
export function Auth({ session }: AuthProps) {
  const { phase, title } = session;
  const hint =
    session.hint ||
    (session.connectingChatGPT && phase === 'login'
      ? 'Sign in to choose how ChatGPT can use your reMarkable library.'
      : '');
  if (session.connectingChatGPT && session.library) {
    return (
      <Suspense fallback={<output>Loading ChatGPT settings…</output>}>
        <ChatGPTSharing session={session} library={session.library} />
      </Suspense>
    );
  }
  if (phase === 'loading' || phase === 'library') return null;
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
