import { useState } from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { parse } from 'yaml';
import type { SyncRedactionsResponse } from '@peasant-labs/schema';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import { PublishProvider } from '@/contexts/PublishContext';
import { PushStep } from '@/components/share/PushStep';
import { RedactionStep, RedactionStepLabels } from '@/components/share/RedactionStep';
import type { ShareFooterActions } from '@/components/share/footer-actions';
import { HiddenDetailLabels } from '@/lib/share/hiddenDetails';
import type { RedactionCache } from '@/lib/share/redactionScan';
import { DEFAULT_REDACTION_LEVEL } from '@/lib/share/redactions';
import source from '@/lib/share/testdata/hidden_details.yaml?raw';
import { REDACTION_STEP_SESSION } from '@/test/fixtures/redaction-step';

/** The review step and the publish step, from the scan's answer to the text a reader sees. */
interface ScanRule { id: string; category: string; count: number; texts?: string[]; listed?: number }
interface Case { name: string; sessions: { places: number; rules: ScanRule[] }[]; summary: string; rows: string[] }
const fixture = parse(source) as { requiredNames: string[]; cases: Case[] };

function scanAnswer({ places, rules }: Case['sessions'][number]): SyncRedactionsResponse {
  return {
    total: places,
    categories: rules.map((rule) => ({
      category: rule.category,
      totalCount: rule.count,
      rules: [{
        ruleId: rule.id,
        displayName: rule.id,
        count: rule.count,
        items: (rule.texts ?? Array.from({ length: rule.listed ?? 0 }, (_, index) => `${rule.id} ${index}`)).map((originalText, index) => ({
          category: rule.category, ruleId: rule.id, ruleDisplayName: rule.id, originalText, redactedReplacement: '<REDACTED>',
          description: rule.id, lineNumber: index + 1, contextBefore: [], contextAfter: [],
        })),
      }],
    })),
  };
}

function mount(entry: Case) {
  const sessions = entry.sessions.map((_, index) => ({ ...REDACTION_STEP_SESSION, id: `sess-${index}` }));
  const ids = new Set(sessions.map((session) => session.id));
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://mounted.test');
    if (url.pathname === LocalRoute.GetSyncRedactions.path()) {
      const index = sessions.findIndex((session) => session.id === url.searchParams.get('session_id'));
      return Response.json(scanAnswer(entry.sessions[index]));
    }
    if (url.pathname === LocalRoute.ListVillageCollectives.path()) return Response.json({ collectives: [] });
    if (url.pathname === LocalRoute.ListPublications.path()) return Response.json({ publications: [] });
    return Response.json({});
  }));
  function Wizard() {
    const [cache, setCache] = useState<RedactionCache>(() => new Map());
    const [actions, setActions] = useState<ShareFooterActions | null>(null);
    const [publishing, setPublishing] = useState(false);
    return <>
      {publishing
        ? <PushStep sessions={sessions} selectedIds={ids} cache={cache} onFooterActionsChange={setActions} />
        : <RedactionStep sessions={sessions} selectedIds={ids} redactionLevel={DEFAULT_REDACTION_LEVEL} onLevelChange={() => {}}
          onNext={() => setPublishing(true)} onFooterActionsChange={setActions} cache={cache} onCacheChange={setCache} />}
      <footer>{actions && <button type="button" disabled={actions.primary.disabled} onClick={actions.primary.onClick}>{actions.primary.label}</button>}</footer>
    </>;
  }
  render(<Wizard />, { wrapper: PublishProvider });
}

describe('how much a publish hides', () => {
  afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

  it('keeps every required case', () => {
    expect(fixture.cases.map((entry) => entry.name).sort()).toEqual([...fixture.requiredNames].sort());
  });

  it.each(fixture.cases)('says one number in the review and in the publish step: $name', async (entry) => {
    const user = userEvent.setup();
    mount(entry);
    const review = await screen.findByRole('region', { name: RedactionStepLabels.Review });
    expect(review.querySelector('.rdx-summary-total')).toHaveTextContent(new RegExp(`^${entry.summary}$`));
    expect(screen.getAllByText(HiddenDetailLabels.CountsOnce)).toHaveLength(1);
    // The review shows what will be hidden. Nothing in it changes what is sent.
    for (const button of within(review).queryAllByRole('button')) expect(button).not.toHaveAccessibleName(/keep|revert/);
    const listed = entry.sessions.flatMap(({ rules }) => rules).reduce((sum, rule) => sum + (rule.texts?.length ?? rule.listed ?? 0), 0);
    expect([...review.querySelectorAll('.rdx-card')]).toHaveLength(listed);

    const next = await screen.findByRole('button', { name: RedactionStepLabels.Next });
    await vi.waitFor(() => expect(next).toBeEnabled());
    await user.click(next);
    await vi.waitFor(() => expect([...document.querySelectorAll('.share-send-what .share-send-state')].map((row) => row.textContent)).toEqual(entry.rows));
    expect(screen.queryByText(HiddenDetailLabels.CountsOnce)).toBeNull();
  });
});
