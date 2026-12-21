import { useEffect, useState, type ReactNode } from 'react';

import { Button } from '@/components/ui/button';
import { Popover, PopoverTrigger, PopoverContent } from '@/components/ui/popover';

import { PasskeySetup } from '../auth/PasskeySetup';
import type { ReaderSession } from '../auth/useReaderSession';
import { Icon } from '../components/Icon';

type Connection = ReaderSession['chatGPTConnection'];

function ChatGPTConnection({ connection }: { connection: Connection }) {
  const [connected, setConnected] = useState(false);
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState('');
  useEffect(() => {
    let active = true;
    void connection('GET').then(
      (enabled) => {
        if (active) setConnected(enabled);
      },
      () => {
        if (active) setMessage('Could not check the ChatGPT connection.');
      },
    );
    return () => {
      active = false;
    };
  }, [connection]);
  async function disconnect() {
    if (!window.confirm('Stop future PDF uploads from ChatGPT to this library?')) return;
    setBusy(true);
    try {
      setConnected(await connection('DELETE'));
      setMessage('ChatGPT disconnected.');
    } catch {
      setMessage('Could not disconnect ChatGPT. Try again.');
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      {connected && (
        <Button variant='ghost' className='justify-start' onClick={disconnect} disabled={busy}>
          Disconnect ChatGPT
        </Button>
      )}
      {message && <output className='text-muted-foreground'>{message}</output>}
    </>
  );
}

export default function AccountMenu({
  forget,
  chatGPTConnection,
  children,
}: {
  forget: () => void;
  chatGPTConnection?: Connection;
  children: ReactNode;
}) {
  return (
    <Popover>
      <PopoverTrigger asChild>
        <Button variant='ghost' size='icon' aria-label='Account menu'>
          <Icon name='ellipsis' size={19} />
        </Button>
      </PopoverTrigger>
      <PopoverContent aria-label='Account settings' align='end' className='grid gap-2 text-xs'>
        {children}
        {window.PublicKeyCredential && <PasskeySetup />}
        <Button variant='ghost' className='justify-start' onClick={forget}>
          Sign out
        </Button>
        {chatGPTConnection && <ChatGPTConnection connection={chatGPTConnection} />}
      </PopoverContent>
    </Popover>
  );
}
