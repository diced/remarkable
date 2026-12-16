import { useState } from 'react';

import { Button } from '@/components/ui/button';

import { sides, type Crop, type Tool, type SourceGroup } from './editorModel';
import type { PageCommand } from './pageCommands';

type Props = {
  count: number;
  selectedCount: number;
  busy: boolean;
  tool: Tool;
  crop: Crop;
  setCrop: (crop: Crop) => void;
  validCrop: boolean;
  groups: SourceGroup[];
  onEdit: (edit: PageCommand) => void;
  onSelectAll: (all: boolean) => void;
  selectAnnotated: (before: boolean, after: boolean) => void;
};
export function EditorActions({
  count,
  selectedCount,
  busy,
  tool,
  crop,
  setCrop,
  validCrop,
  groups,
  onEdit,
  onSelectAll,
  selectAnnotated,
}: Props) {
  const [note, setNote] = useState<'blank' | 'lined'>('lined');
  const [reverse, setReverse] = useState(false);
  const [front, setFront] = useState('');
  const [back, setBack] = useState('');
  const [before, setBefore] = useState(false),
    [after, setAfter] = useState(false);
  const [position, setPosition] = useState('');
  const fronts = groups.find((g) => g.id === front) ?? groups[0];
  const backs = groups.find((g) => g.id === back && g !== fronts) ?? groups.find((g) => g !== fronts);
  const destination = Number(position);
  const lastPosition = count - selectedCount + 1;
  const movable = selectedCount > 0 && selectedCount < count;
  const canMove = movable && Number.isInteger(destination) && destination >= 1 && destination <= lastPosition;
  function move() {
    if (!canMove) return;
    onEdit({ type: 'move', index: destination - 1 });
    setPosition('');
  }
  function apply() {
    switch (tool) {
      case 'interleave':
        if (fronts && backs) onEdit({ type: 'interleave', front: fronts, back: backs, reverse });
        break;
      case 'notes':
        onEdit({ type: 'notes', paper: note });
        break;
      case 'crop':
        if (validCrop) onEdit({ type: 'crop', crop });
        break;
      case 'split':
        onEdit({ type: 'split' });
        break;
      case 'annotated':
        selectAnnotated(before, after);
        break;
    }
  }
  const selectionText = selectedCount + ' selected';
  const canApply =
    tool === 'interleave'
      ? !!backs
      : tool === 'annotated'
        ? groups.some((g) => 'doc' in g.source)
        : selectedCount > 0 && (tool !== 'crop' || validCrop);

  return (
    <fieldset className='pdf-actions' disabled={busy}>
      <legend className='sr-only'>Selection actions</legend>
      {tool !== 'interleave' && tool !== 'annotated' && (
        <>
          <span className='pdf-count'>{selectionText}</span>
          <Button
            variant='ghost'
            size='sm'
            type='button'
            onClick={() => onSelectAll(true)}
            disabled={!count || selectedCount === count}
          >
            Select all
          </Button>
          <Button
            variant='ghost'
            size='sm'
            type='button'
            onClick={() => onSelectAll(false)}
            disabled={!selectedCount}
          >
            Clear
          </Button>
        </>
      )}
      {tool === 'arrange' ? (
        <>
          <label>
            Move to{' '}
            <input
              type='number'
              min='1'
              max={lastPosition}
              disabled={!movable}
              aria-invalid={movable && !!position && !canMove}
              title={`Position from 1 to ${lastPosition}`}
              onKeyDown={(event) => {
                if (event.key === 'Enter' && !event.nativeEvent.isComposing) {
                  event.preventDefault();
                  move();
                }
              }}
              placeholder='#'
              value={position}
              aria-label='Destination page position'
              onChange={(e) => setPosition(e.target.value)}
            />
          </label>
          <Button variant='ghost' size='sm' type='button' disabled={!canMove} onClick={move}>
            Move
          </Button>
          <Button
            variant='ghost'
            size='sm'
            type='button'
            disabled={!movable}
            onClick={() => onEdit({ type: 'keep' })}
          >
            Keep selected
          </Button>
          <Button
            variant='ghost'
            size='sm'
            type='button'
            disabled={!selectedCount}
            onClick={() => onEdit({ type: 'remove' })}
          >
            Remove
          </Button>
        </>
      ) : (
        <>
          {tool === 'crop' &&
            sides.map((side) => (
              <label key={side}>
                {side[0].toUpperCase() + side.slice(1)}
                <input
                  aria-label={side + ' margin percent'}
                  type='number'
                  min='0'
                  max='99'
                  step='0.5'
                  value={Number.isNaN(crop[side]) ? '' : crop[side]}
                  onChange={(e) => setCrop({ ...crop, [side]: e.currentTarget.valueAsNumber })}
                />
                %
              </label>
            ))}
          {tool === 'notes' && (
            <select
              aria-label='Note paper'
              value={note}
              onChange={(e) => setNote(e.target.value as typeof note)}
            >
              <option value='lined'>Lined paper</option>
              <option value='blank'>Blank paper</option>
            </select>
          )}
          {tool === 'interleave' && (
            <>
              {groups.length < 2 ? (
                <span>Add a second PDF to interleave scans.</span>
              ) : (
                <>
                  <label>
                    Fronts{' '}
                    <select aria-label='Fronts' value={fronts.id} onChange={(e) => setFront(e.target.value)}>
                      {groups.map((g) => (
                        <option key={g.id} value={g.id}>
                          {g.source.name}
                        </option>
                      ))}
                    </select>
                  </label>
                  <label>
                    Backs{' '}
                    <select aria-label='Backs' value={backs?.id} onChange={(e) => setBack(e.target.value)}>
                      {groups
                        .filter((g) => g !== fronts)
                        .map((g) => (
                          <option key={g.id} value={g.id}>
                            {g.source.name}
                          </option>
                        ))}
                    </select>
                  </label>
                  <label>
                    <input type='checkbox' checked={reverse} onChange={(e) => setReverse(e.target.checked)} />{' '}
                    Reverse backs
                  </label>
                </>
              )}
            </>
          )}
          {tool === 'annotated' && (
            <>
              <label>
                <input type='checkbox' checked={before} onChange={(e) => setBefore(e.target.checked)} /> Page
                before
              </label>
              <label>
                <input type='checkbox' checked={after} onChange={(e) => setAfter(e.target.checked)} /> Page
                after
              </label>
            </>
          )}
          <Button
            variant='ghost'
            size='sm'
            type='button'
            className='pdf-action-apply'
            disabled={!canApply}
            onClick={apply}
          >
            {
              {
                crop: 'Apply crop',
                notes: 'Insert after selected',
                split: 'Split selected',
                interleave: 'Interleave',
                annotated: 'Select pages',
              }[tool]
            }
          </Button>
        </>
      )}
    </fieldset>
  );
}
