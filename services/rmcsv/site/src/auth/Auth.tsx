import { Button } from '@/components/ui/button';

import { LoginForm } from './LoginForm';
import type { ReaderSession } from './useReaderSession';

type AuthProps = { session: ReaderSession };
export function Auth({ session }: AuthProps) {
  const { phase, title } = session;
  const hint =
    session.hint ||
    (session.connectingChatGPT && phase === 'login'
      ? 'Sign in to review a request from ChatGPT to send PDFs to your reMarkable.'
      : '');
  if (session.connectingChatGPT && session.library) {
    return (
      <section className='mx-auto my-8 grid max-w-[23rem] gap-4 px-(--page-gutter) text-sm leading-relaxed'>
        <h1 className='text-2xl font-semibold tracking-tight'>Connect ChatGPT?</h1>
        <p>
          Allow ChatGPT to add PDFs to this reMarkable library for 30 days. ChatGPT cannot read, edit or
          delete your existing documents.
        </p>
        <p className='text-xs text-muted-foreground'>
          This server receives each PDF before encrypting it for sync. Your existing library stays encrypted.
          Update the tablet proxy before sending files.
        </p>
        <p className='text-xs text-muted-foreground'>
          Continue only if you started this request in ChatGPT. Connecting replaces any previous ChatGPT
          connection. You can disconnect in the account menu.
        </p>
        <div className='flex flex-wrap gap-2'>
          <Button disabled={session.busy} onClick={session.approveChatGPT}>
            Allow PDF uploads
          </Button>
          <Button
            variant='outline'
            disabled={session.busy}
            onClick={() => location.replace(new URL('.', location.href))}
          >
            Cancel
          </Button>
        </div>
      </section>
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
