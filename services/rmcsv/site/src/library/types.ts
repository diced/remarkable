import type { SignedHead } from '../protocol/types';

export type { SignedHead } from '../protocol/types';

export type SaveCheckpoint = (
  head: SignedHead,
  verifyAncestor: (earlier: SignedHead) => Promise<void>,
) => Promise<void>;

export interface LibraryDocument {
  id: string;
  title: string;
  kind: 'folder' | 'notebook' | 'pdf' | 'epub';
  parent: string;
  folder: string;
  modified: number | null;
  lastOpenedPage?: number;
  pinned: boolean;
  trash: boolean;
  inheritedTrash: boolean;
}

// The existing download API uses false for a native archive, true for the original PDF.
export type DownloadFormat = boolean | 'epub';
export type Download = (doc: LibraryDocument, format: DownloadFormat) => Promise<void>;

export type LibraryChange =
  | { action: 'upload'; parent: string; name: string; format: 'pdf' | 'epub' | 'rmdoc' }
  | { action: 'folder'; parent: string; name: string }
  | { action: 'rename'; document: string; name: string }
  | { action: 'move' | 'restore'; document: string; parent: string }
  | { action: 'favorite'; document: string; favorite: boolean }
  | { action: 'trash'; document: string };
export type SubmitChange = (
  change: LibraryChange,
  file: Blob | undefined,
  signal: AbortSignal,
  authorize?: () => Promise<void>,
) => Promise<string>;

export type SignedLibrary = Omit<Library, 'submitChange' | 'dismissIssue' | 'issues'>;
export interface SyncIssue {
  id: string;
  name: string;
  message: string;
  dismissible: boolean;
  original?: { filename: string; read(signal: AbortSignal): Promise<Blob> };
}
export type ScreenPath = 'direct' | 'relay';

export interface Library {
  issues: readonly SyncIssue[];
  dismissIssue(id: string, signal: AbortSignal, authorize?: () => Promise<void>): Promise<void>;
  liveScreen(
    signal: AbortSignal,
    receive: (message: Uint8Array<ArrayBuffer>) => Promise<boolean>,
    active: (path: ScreenPath) => void,
  ): Promise<'idle' | 'unsupported' | 'ended'>;
  head: SignedHead;
  submitChange: SubmitChange;
  docs: ReadonlyMap<string, LibraryDocument>;
  files(id: string): string[];
  /** Each read owns its backing buffer. Callers may clear it or transfer it to a worker. */
  readFile(
    id: string,
    path: string,
    maxBytes?: number,
    signal?: AbortSignal,
  ): Promise<Uint8Array<ArrayBuffer>>;
  download(id: string, format: DownloadFormat, signal?: AbortSignal): Promise<Blob>;
}
