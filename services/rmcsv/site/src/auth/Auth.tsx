import { lazy, Suspense } from 'react';
import { Button } from '@/components/ui/button';

import { LoginForm } from './LoginForm';
import type { ReaderSession } from './useReaderSession';

const ChatGPTSharing = lazy(() => import('./ChatGPTSharing'));

type AuthProps = { session: ReaderSession };
export function Auth({ session }: AuthProps) {
  const { phase, title } = session;
  if (session.connectingChatGPT && new URLSearchParams(location.search).get('chatgpt_scope') === 'pdf') {
    return (
      <section className='mx-auto my-6 grid max-w-[28rem] gap-3 px-(--page-gutter)'>
        <h1 className='text-2xl font-semibold'>ChatGPT requested PDF uploads only</h1>
        <p className='text-sm leading-relaxed'>
          To share your library, refresh the rmcsv tools in ChatGPT and reconnect. If you see this again,
          recreate the custom app with the same server URL.
        </p>
        <code className='text-sm wrap-anywhere'>{location.origin}/mcp</code>
      </section>
    );
  }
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
