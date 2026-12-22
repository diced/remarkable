import { useEffect, useState, type ReactNode } from 'react';

import { Button } from '@/components/ui/button';
import { Popover, PopoverTrigger, PopoverContent } from '@/components/ui/popover';

import { PasskeySetup } from '../auth/PasskeySetup';
import ChatGPTSharing from '../auth/ChatGPTSharing';
import type { ChatGPTConnection } from '../auth/chatGPT';
import type { ReaderSession } from '../auth/useReaderSession';
import { Icon } from '../components/Icon';

type Connection = ReaderSession['chatGPTConnection'];

function ChatGPTSettings({
  connection,
  manage,
}: {
  connection: Connection;
  manage: (status: ChatGPTConnection) => void;
}) {
  const [status, setStatus] = useState<ChatGPTConnection | null>(null);
  const [message, setMessage] = useState('');
  useEffect(() => {
    let active = true;
    void connection('GET').then(
      (enabled) => {
        if (active) setStatus(enabled);
      },
      () => {
        if (active) setMessage('Could not check the ChatGPT connection.');
      },
    );
    return () => {
      active = false;
    };
  }, [connection]);
  return (
    <>
      {status && (
        <Button variant='ghost' className='justify-start' onClick={() => manage(status)}>
          Manage ChatGPT
        </Button>
      )}
      {message && <output className='text-muted-foreground'>{message}</output>}
    </>
  );
}

export default function AccountMenu({
  forget,
  chatGPT,
  children,
}: {
  forget: () => void;
  chatGPT?: ReaderSession;
  children: ReactNode;
}) {
  const [open, setOpen] = useState(false);
  const [status, setStatus] = useState<ChatGPTConnection | null>(null);
  return (
    <>
      <Popover open={open} onOpenChange={setOpen}>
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
          {chatGPT && (
            <ChatGPTSettings
              connection={chatGPT.chatGPTConnection}
              manage={(value) => {
                setOpen(false);
                setStatus(value);
              }}
            />
          )}
        </PopoverContent>
      </Popover>
      {status && chatGPT?.library && (
        <ChatGPTSharing
          session={chatGPT}
          library={chatGPT.library}
          connection={status}
          onClose={() => setStatus(null)}
        />
      )}
    </>
  );
}
