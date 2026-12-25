'use client';

import { lazy, Suspense, useMemo, useRef, useState } from 'react';
import { Search, X } from 'lucide-react';
import { Checkbox, Select, SelectionNodeKind, SelectionTree, Skeleton, Switch } from '@/lib/ft-ui';
import PreviewSlot, { PreviewSlotContent } from '@/components/kickstart/PreviewSlot';
import { feedbackMaskProps } from '@/lib/feedback/masking';
import { MaskCategory } from '@/lib/feedback/types';
import { describeRows, foldableIds, foldedAtFirst, harnessesOf, newestFirst, selectableIds, sessionRows, viewForest, type ForestNode } from '@/lib/setup/forest';
import { formatCount } from '@/lib/setup/format';
import { harnessMarkColors } from '@/lib/setup/harnessMarks';
import { LastActive } from '@/lib/setup/lastActive';
import { harnessName } from '@/lib/harnessName';
import { useSlashFocus } from '@/lib/setup/useSetupKeys';

// The transcript viewer is large; it loads the first time a session is previewed.
const SessionPreview = lazy(() => import('@/components/kickstart/SessionPreview'));

const ALL_HARNESSES_OPTION = '';

/**
 * The sessions of the served forest with the ways to narrow them: search, one
 * harness, how recently they were active, and grouping by Git branch. Narrowing changes the rows that are drawn
 * and never the choice, and the newest come first: a chosen session that is not drawn stays chosen, and
 * "select all" acts on the drawn rows only.
 */
export function FirstSessionsList({
  nodes,
  chosen,
  onSelectionChange,
  sessionId,
  scanGeneration,
}: {
  nodes: readonly ForestNode[];
  chosen: readonly string[];
  onSelectionChange: (ids: readonly string[]) => void;
  /** The setup session previews are read through, or null while there is none. */
  sessionId: string | null;
  /** How many scans ended here: a preview is read again after each. */
  scanGeneration: number;
}) {
  const [query, setQuery] = useState('');
  const [harness, setHarness] = useState<string | null>(null);
  const [byBranch, setByBranch] = useState(true);
  const [previewId, setPreviewId] = useState<string | null>(null);
  const [lastActive, setLastActive] = useState(LastActive.AnyTime);
  // Null until the reader folds or opens a row: the list then decides by its length.
  const [foldedByReader, setFolded] = useState<readonly string[] | null>(null);
  // One moment for the whole visit, so a row's age and the filter always agree.
  const [now] = useState(() => new Date());
  const search = useRef<HTMLInputElement>(null);
  useSlashFocus(() => search.current?.focus());

  const rows = useMemo(() => newestFirst(viewForest(nodes, { query, harness, lastActive, byBranch }, now)), [nodes, query, harness, lastActive, byBranch, now]);
  const harnesses = useMemo(() => harnessesOf(nodes), [nodes]);
  const timed = useMemo(() => nodes.some((node) => node.lastActiveAt !== undefined), [nodes]);
  const markColors = useMemo(() => harnessMarkColors(harnesses), [harnesses]);
  const drawn = useMemo(() => sessionRows(rows).length, [rows]);
  const described = useMemo(() => describeRows(rows, now), [rows, now]);
  const foldable = useMemo(() => foldableIds(rows), [rows]);
  // Counted on the whole forest, so narrowing the list does not spring it open.
  const atFirst = useMemo(() => foldedAtFirst(nodes), [nodes]);
  const folded = foldedByReader ?? atFirst;
  const allFolded = foldable.length > 0 && foldable.every((id) => folded.includes(id));
  const selectable = useMemo(() => selectableIds(rows), [rows]);
  const held = useMemo(() => new Set(chosen), [chosen]);
  const heldHere = selectable.filter((id) => held.has(id)).length;
  const selectAll = () => {
    const here = new Set(selectable);
    onSelectionChange(heldHere === selectable.length ? chosen.filter((id) => !here.has(id)) : [...chosen, ...selectable.filter((id) => !held.has(id))]);
  };
  const previewRow = previewId === null ? null : nodes.find((node) => node.id === previewId && node.kind === SelectionNodeKind.Session.wire) ?? null;

  return (
    <>
      <div className="setup-tools">
        <div className="setup-search">
          <Search aria-hidden="true" />
          <input
            ref={search}
            type="search"
            aria-label="search sessions"
            placeholder="search sessions"
            value={query}
            onChange={(event) => {
              setQuery(event.target.value);
              // A match inside a folded row would not be seen.
              setFolded(event.target.value.trim() === '' ? null : []);
            }}
            onKeyDown={(event) => {
              if (event.key !== 'Escape') return;
              if (query !== '') {
                setQuery('');
                setFolded(null);
              } else event.currentTarget.blur();
            }}
            {...feedbackMaskProps(MaskCategory.SensitiveInputs)}
          />
          <kbd className="kbd" aria-hidden="true">/</kbd>
        </div>
        {harnesses.length > 1 && (
          <Select aria-label="harness" className="setup-harness" value={harness ?? ALL_HARNESSES_OPTION} onChange={(event) => setHarness(event.target.value === ALL_HARNESSES_OPTION ? null : event.target.value)}>
            <option value={ALL_HARNESSES_OPTION}>harness: all</option>
            {harnesses.map((name) => (
              <option key={name} value={name}>
                {harnessName(name)}
              </option>
            ))}
          </Select>
        )}
        {timed && (
          <Select aria-label="last active" className="setup-active" value={lastActive.value} onChange={(event) => setLastActive(LastActive.parse(event.target.value))}>
            {LastActive.all.map((member) => (
              <option key={member.value} value={member.value}>
                last active: {member.label}
              </option>
            ))}
          </Select>
        )}
      </div>
      <div className="setup-tree-head">
        <Checkbox
          checked={selectable.length > 0 && heldHere === selectable.length}
          indeterminate={heldHere > 0 && heldHere < selectable.length}
          disabled={selectable.length === 0}
          onChange={selectAll}
        >
          select all <span className="setup-dim">{formatCount(drawn)} {drawn === 1 ? 'session' : 'sessions'}</span>
        </Checkbox>
        {foldable.length > 0 && (
          <button type="button" className="setup-link setup-fold" onClick={() => setFolded(allFolded ? [] : foldable)}>
            {allFolded ? 'expand all' : 'collapse all'}
          </button>
        )}
        <span className="setup-tree-group">
          <Switch id="setup-by-branch" checked={byBranch} onChange={setByBranch} />
          <label htmlFor="setup-by-branch">group by Git branch</label>
        </span>
      </div>
      <div className="setup-pick" data-preview={previewRow !== null || undefined}>
        <div className="setup-tree" style={markColors} {...feedbackMaskProps(MaskCategory.TranscriptContent)}>
          {drawn === 0 ? (
            <p className="setup-sub setup-nothing" role="status">no session matches.</p>
          ) : (
            <SelectionTree nodes={described} value={chosen} collapsedIds={folded} onCollapsedChange={setFolded} onSelectionChange={onSelectionChange} onPreview={setPreviewId} previewId={previewId} ariaLabel="sessions to import" />
          )}
        </div>
        {previewRow !== null && sessionId !== null && (
          <div className="setup-preview" {...feedbackMaskProps(MaskCategory.TranscriptContent)}>
            <button type="button" className="setup-preview-close" aria-label="close preview" onClick={() => setPreviewId(null)}>
              <X aria-hidden="true" />
            </button>
            <Suspense fallback={<PreviewSlot content={PreviewSlotContent.State}><Skeleton label="reading the preview" avatar={false} lines={2} /></PreviewSlot>}>
              <SessionPreview sessionId={sessionId} nodeId={previewRow.id} label={previewRow.label} scanGeneration={scanGeneration} />
            </Suspense>
          </div>
        )}
      </div>
    </>
  );
}
