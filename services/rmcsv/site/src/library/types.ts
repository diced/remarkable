import type { SignedHead } from '../protocol/types';

export type { SignedHead } from '../protocol/types';

export interface LibraryDocument {
  id: string;
  title: string;
  kind: 'folder' | 'notebook' | 'pdf' | 'epub';
  parent: string;
  folder: string;
  modified: number | null;
  pinned: boolean;
  trash: boolean;
}

// The existing download API uses false for a native archive, true for the original PDF.
export type DownloadFormat = boolean | 'epub';
export type Download = (doc: LibraryDocument, format: DownloadFormat) => Promise<void>;

export interface Library {
  head: SignedHead;
  docs: ReadonlyMap<string, LibraryDocument>;
  files(id: string): string[];
  readFile(
    id: string,
    path: string,
    maxBytes?: number,
    signal?: AbortSignal,
  ): Promise<Uint8Array<ArrayBuffer>>;
  download(id: string, format: DownloadFormat, signal?: AbortSignal): Promise<Blob>;
}
