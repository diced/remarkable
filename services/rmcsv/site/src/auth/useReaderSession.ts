import { useState, useEffect, useRef } from 'react';
import { openSession, readLaunchLink, initial, type SessionView, type LaunchLink } from './sessionController';
type SessionController = ReturnType<typeof openSession>;
export type ReaderSession = SessionView &
  Omit<SessionController, 'start' | 'dispose'> & { readyToBrowse: boolean };

export function useReaderSession(): ReaderSession {
  const [view, setView] = useState(initial);
  const [session, setSession] = useState(() => openSession(setView));
  const current = useRef(session);
  const launch = useRef<LaunchLink | null>(null);
  useEffect(() => {
    launch.current ??= readLaunchLink();
    if (current.current.signal.aborted) {
      current.current = openSession(setView);
      setSession(current.current);
    }
    const active = current.current;
    active.start(launch.current);
    return () => active.dispose();
  }, []);
  return { ...session, ...view, readyToBrowse: Boolean(view.library) };
}
