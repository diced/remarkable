import { lazy, useEffect, useRef, useState, type RefObject } from 'react';

import type { Library } from '../library/types';

const ExportPanel = lazy(async () => ({ default: (await import('../export/ExportPanel')).ExportPanel }));
const ToolsView = lazy(() => import('../pdf-tools/ToolsView'));
export function ExportWorkspace({
  library,
  id,
  page,
  panel,
  collection,
  files,
  signal,
  requireCurrent,
  close,
  leaveWarning,
}: {
  library: Library;
  id: string;
  page: number;
  panel: 'export' | 'tools';
  collection: boolean;
  files: File[];
  signal: AbortSignal;
  requireCurrent: () => Promise<void>;
  close: () => void;
  leaveWarning: RefObject<string>;
}) {
  const tools = panel === 'tools';
  const workspace = useRef<HTMLDivElement>(null);
  useEffect(() => {
    function escape(event: KeyboardEvent) {
      const target = event.target,
        root = workspace.current;
      if (
        event.key !== 'Escape' ||
        event.repeat ||
        event.defaultPrevented ||
        event.isComposing ||
        !root ||
        !(target instanceof Node)
      )
        return;
      if (!root.contains(target) && !target.contains(root)) return;
      if (target instanceof HTMLSelectElement) return;
      event.preventDefault();
      if (target instanceof HTMLInputElement) target.blur();
      else close();
    }
    window.addEventListener('keydown', escape);
    return () => window.removeEventListener('keydown', escape);
  }, [close]);
  const [visitedTools, setVisitedTools] = useState(tools);
  if (tools && !visitedTools) setVisitedTools(true);
  const switchTo = (next: 'export' | 'tools') => {
    window.location.hash = location.hash.replace(/\/(?:export|tools)(?=\?|$)/, '/' + next);
  };
  return (
    <div ref={workspace}>
      {!tools && (
        <ExportPanel
          library={library}
          documentID={id}
          currentPage={page}
          sessionSignal={signal}
          requireCurrent={requireCurrent}
          onClose={close}
          onTools={() => switchTo('tools')}
        />
      )}
      {(tools || visitedTools) && (
        <div hidden={!tools}>
          <ToolsView
            library={library}
            id={id}
            page={page}
            collection={collection}
            files={files}
            signal={signal}
            requireCurrent={requireCurrent}
            close={close}
            leaveWarning={leaveWarning}
            standard={() => switchTo('export')}
          />
        </div>
      )}
    </div>
  );
}
