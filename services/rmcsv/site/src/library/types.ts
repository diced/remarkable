import type { SignedHead } from '../protocol/types';
import type { createPageCollection } from '../pdf-tools/pageCollection';

export type { SignedHead } from '../protocol/types';

export type SaveCheckpoint = (
  head: SignedHead,
  verifyAncestor: (earlier: SignedHead) => Promise<void>,
) => Promise<void>;

export interface LibraryDocument {
  id: string;
  /** Identifies unchanged files across refreshes in this session. */
  version: string;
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

export type DownloadFormat = 'rmdoc' | 'pdf' | 'epub';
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

export type SignedLibrary = Omit<
  Library,
  'submitChange' | 'dismissIssue' | 'issues' | 'remainingChanges' | 'collection'
>;
export interface SyncIssue {
  id: string;
  name: string;
  message: string;
  dismissible: boolean;
  original?: { filename: string; read(signal: AbortSignal): Promise<Blob> };
}
export type ScreenPath = 'direct' | 'relay';
export type ScreenProgress = 'waiting' | 'partial' | 'live';
export type ScreenResult = 'idle' | 'unsupported' | 'busy' | 'ended';

export interface Library {
  issues: readonly SyncIssue[];
  remainingChanges: number;
  collection: ReturnType<typeof createPageCollection>;
  dismissIssue(id: string, signal: AbortSignal, authorize?: () => Promise<void>): Promise<void>;
  liveScreen(
    signal: AbortSignal,
    receive: (message: Uint8Array<ArrayBuffer>) => Promise<ScreenProgress | undefined>,
    active: (path: ScreenPath) => void,
  ): Promise<ScreenResult>;
  head: SignedHead;
  submitChange: SubmitChange;
  docs: ReadonlyMap<string, LibraryDocument>;
  files(id: string): string[];
  /** A bounded read-ahead window for the opened notebook's signed scenes. */
  sceneReader?(id: string): {
    prepare(paths: string[], signal: AbortSignal): Promise<void>;
    read(path: string, signal: AbortSignal): Promise<Uint8Array<ArrayBuffer>>;
  };
  /** Each read owns its backing buffer. Callers may clear it or transfer it to a worker. */
  readFile(
    id: string,
    path: string,
    maxBytes?: number,
    signal?: AbortSignal,
  ): Promise<Uint8Array<ArrayBuffer>>;
  download(id: string, format: DownloadFormat, signal?: AbortSignal): Promise<Blob>;
}
