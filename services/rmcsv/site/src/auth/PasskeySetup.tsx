export function PasskeySetup() {
  return (
    <details className='text-xs text-muted-foreground'>
      <summary>Set up a passkey</summary>
      <ol className='mt-1 list-decimal space-y-1 ps-6 leading-relaxed'>
        <li>
          On your tablet, run <code>~/rmcsv-proxy link</code>.
        </li>
        <li>
          Open the private link within five minutes in a browser where you’re signed out. Choose{' '}
          <strong>Create a passkey</strong>.
        </li>
        <li>When the browser and tablet show the same code, press Enter on the tablet.</li>
      </ol>
    </details>
  );
}
