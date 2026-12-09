import { type ReactNode } from 'react';

import { Button } from '@/components/ui/button';
import { Popover, PopoverTrigger, PopoverContent } from '@/components/ui/popover';

import { PasskeySetup } from '../auth/PasskeySetup';
import { Icon } from '../components/Icon';

export default function AccountMenu({ forget, children }: { forget: () => void; children: ReactNode }) {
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
      </PopoverContent>
    </Popover>
  );
}
