import { useCallback, useState } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import {
  RedactionStep,
  RedactionStepLabels,
  type RedactionCache,
} from '@/components/share/RedactionStep';
import {
  DEFAULT_REDACTION_LEVEL,
  type SelectableRedactionLevel,
} from '@/lib/share/redactions';
import * as redactionsApi from '@/lib/share/redactions';
import { RedactionScanError, refusedScanFailure, unreachableScanFailure } from '@/lib/share/scanFailure';
import {
  REDACTION_STEP_FAILURE_EXPECTATIONS,
  REDACTION_STEP_MATCH,
  REDACTION_STEP_MOCK_EXPECTATIONS,
  REDACTION_STEP_REFRESHED_MATCH,
  REDACTION_STEP_SCAN_FAILURE,
  REDACTION_STEP_SECOND_SESSION,
  REDACTION_STEP_SESSION,
  REDACTION_STEP_STANDARD_MATCH,
} from '@/test/fixtures/redaction-step';
import { REDACTION_PREVIEW_UNKNOWN_ITEM_ERROR } from '@/test/fixtures/redaction-preview';
import { boundaryDomain, boundaryResponse, REDACTION_REVIEW_BOUNDARIES } from '@/test/fixtures/redaction-review-boundaries';
import { clientFailures, SCAN_REFUSAL_CASES, serverRefusals } from '@/test/fixtures/scan-refusals';
import * as reviewAdapter from '@/lib/share/reviewMatches';
import * as mockData from '@/lib/share/mock-data';
import type { ShareFooterActions } from './footer-actions';
import { unreadPartsLine, UnreadPartsCounting } from '@/lib/share/unreadParts';

vi.mock('@/lib/share/redactions', async (importOriginal) => {
  const actual = await importOriginal<typeof redactionsApi>();
  const fetchRedactionPreview = vi.fn();
  return { ...actual, fetchRedactionPreview, fetchRedactionScan: async (id: string, level: redactionsApi.RedactionLevel) => {
    const redactions = await fetchRedactionPreview(id, level);
    return { redactions, matchCount: redactions.length };
  } };
});

const fetchPreview = vi.mocked(redactionsApi.fetchRedactionPreview);

/** The text an element shows outside any details disclosure. */
function shownOutsideDetails(element: HTMLElement): string {
  const copy = element.cloneNode(true);
  if (!(copy instanceof HTMLElement)) throw new Error('an element clones to an element');
  copy.querySelectorAll('details').forEach((details) => details.remove());
  return copy.textContent ?? '';
}
const SESSIONS = [REDACTION_STEP_SESSION];
const SELECTED = new Set([REDACTION_STEP_SESSION.id]);
const MULTI_SESSIONS = [REDACTION_STEP_SESSION, REDACTION_STEP_SECOND_SESSION];
const MULTI_SELECTED = new Set(MULTI_SESSIONS.map((session) => session.id));

interface HarnessProps {
  multiple?: boolean;
  useMock?: boolean;
  onLevelChange?: (level: SelectableRedactionLevel) => void;
  initialCache?: RedactionCache;
  onNext?: () => void;
  onActions?: (actions: ShareFooterActions | null) => void;
}

function Harness({ multiple = false, useMock = false, onLevelChange, initialCache, onNext = () => {}, onActions }: HarnessProps) {
  const [cache, setCache] = useState<RedactionCache>(() => initialCache ?? new Map());
  const [level, setLevel] = useState<SelectableRedactionLevel>(DEFAULT_REDACTION_LEVEL);
  const [mounted, setMounted] = useState(true);
  const [footerActions, setFooterActions] = useState<import('@/components/share/footer-actions').ShareFooterActions | null>(null);
  const setActions = useCallback((actions: ShareFooterActions | null) => { setFooterActions(actions); onActions?.(actions); }, [onActions]);

  const handleLevelChange = (next: SelectableRedactionLevel) => {
    setLevel(next);
    onLevelChange?.(next);
  };

  return (
    <>
      <button type="button" onClick={() => setMounted((value) => !value)}>
        toggle redaction step
      </button>
      {mounted && (
        <RedactionStep
          sessions={multiple ? MULTI_SESSIONS : SESSIONS}
          selectedIds={multiple ? MULTI_SELECTED : SELECTED}
          redactionLevel={level}
          onLevelChange={handleLevelChange}
          onNext={onNext}
          onFooterActionsChange={setActions}
          cache={cache}
          onCacheChange={setCache}
          useMock={useMock}
        />
      )}
      {footerActions?.secondary && <button type="button" onClick={footerActions.secondary.onClick}>{footerActions.secondary.label}</button>}
      {footerActions?.primary && <button type="button" onClick={footerActions.primary.onClick} disabled={footerActions.primary.disabled} title={footerActions.primary.title}>{footerActions.primary.label}</button>}
    </>
  );
}

describe('RedactionStep → RedactionReview', () => {
  // A finished scan reads the whole session to count the parts left out.
  beforeEach(() => {
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({})));
  });

  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    vi.resetAllMocks();
  });

  // The adapter's own refusal, as the guard words it: the popup shows this
  // failure, and the wizard shows the same one.
  const adapterFailure = reviewAdapter.guardReviewMatches(() => { throw new TypeError('a conversion the guard refuses'); }).failure;

  for (const entry of REDACTION_REVIEW_BOUNDARIES) {
    it(`guards the actual footer and direct callbacks, with recovery: ${entry.name}`, async () => {
      const actual = await vi.importActual<typeof redactionsApi>('@/lib/share/redactions');
      let response = boundaryResponse(entry.source === 'adapter' ? 'none' : entry.mutation);
      vi.stubGlobal('fetch', vi.fn(async () => Response.json(response)));
      fetchPreview.mockImplementation((id, level) => actual.fetchRedactionPreview(id, level));
      const mock = vi.spyOn(mockData, 'fetchMockRedactionPreview').mockReturnValue(boundaryDomain(entry.mutation).map((item) => ({ ...item, minimumLevel: entry.minimumLevel ?? 'standard' })));
      const originalAdapter = reviewAdapter.reviewMatches;
      const adapter = entry.source === 'adapter' ? vi.spyOn(reviewAdapter, 'reviewMatches').mockImplementation((id, redactions) => {
        if (entry.mutation === 'none') throw new TypeError('injected conversion rejection');
        const matches = originalAdapter(id, redactions);
        if (matches[0]) Object.assign(matches[0], { category: 'LOCATION' });
        return matches;
      }) : null;
      const onNext = vi.fn();
      let actions: ShareFooterActions | null = null;
      const onActions = (next: ShareFooterActions | null) => { actions = next; };
      const initialCache: RedactionCache = entry.source === 'cache' ? new Map([[`standard:${REDACTION_STEP_SESSION.id}`, { status: 'success', redactions: boundaryDomain(entry.mutation) }]]) : new Map();
      render(<Harness initialCache={initialCache} useMock={entry.source === 'mock'} onNext={onNext} onActions={onActions} />);
      if (entry.error) {
        expect(await screen.findByRole('alert')).toHaveTextContent(entry.error);
        if (adapter) expect(screen.getByRole('alert')).toHaveTextContent(String(adapterFailure?.line));
        // The count beside the failure is of sessions whose findings the
        // review can read. When the review itself failed it read none, so no
        // count stands beside "the scan failed"; any other failure counts the
        // sessions it did get.
        const count = screen.queryByText(REDACTION_STEP_FAILURE_EXPECTATIONS.countLine);
        if (adapter) {
          expect(count).toBeNull();
          expect(screen.queryByRole('progressbar')).toBeNull();
        } else expect(count).toHaveTextContent(REDACTION_STEP_FAILURE_EXPECTATIONS.allFailure.progressText);
        expect(screen.getByRole('button', { name: 'next: publish' })).toBeDisabled();
        actions!.primary!.onClick();
        expect(onNext).not.toHaveBeenCalled();
        if (entry.source === 'cache') expect(fetchPreview).not.toHaveBeenCalled();
        response = boundaryResponse();
        adapter?.mockRestore();
        mock.mockReturnValue(boundaryDomain('none').map((item) => ({ ...item, minimumLevel: 'standard' })));
        await userEvent.click(await screen.findByRole('button', { name: 'Re-scan' }));
      }
      await waitFor(() => expect(screen.getByRole('button', { name: 'next: publish' })).toBeEnabled());
      for (const item of boundaryDomain('none')) expect(screen.getByText(item.originalText)).toBeInTheDocument();
      const staleContinue = actions!.primary!.onClick;
      const rescan = actions!.secondary!.onClick;
      // The last enabled handler cannot advance even before the scan re-renders.
      await act(async () => { rescan(); staleContinue(); });
      await waitFor(() => expect(screen.getByRole('button', { name: 'next: publish' })).toBeEnabled());
      expect(onNext).not.toHaveBeenCalled();
    });
  }

  it('scans, then renders each detected match as a before-and-after card', async () => {
    render(<Harness useMock />);

    const review = await screen.findByRole('region', { name: 'redaction review' });
    expect(
      within(review).getAllByRole('group', { name: 'before and after redaction' }).length,
    ).toBeGreaterThan(0);
    expect(within(review).getByText('all redacted')).toBeInTheDocument();
    expect(within(review).queryByRole('group', { name: 'redaction level' })).not.toBeInTheDocument();
    expect(screen.queryByText('minimal', { exact: true })).not.toBeInTheDocument();
    expect(screen.queryByText('maximum', { exact: true })).not.toBeInTheDocument();
  });

  it('reviews at the one offered level, applying each rule minimum rather than a display category', async () => {
    // The step used to walk the three-level selector to prove the mock filter
    // honours each rule's own activation minimum. Two of those levels are no
    // longer offered, so the same property is asserted at the level the product
    // actually runs: a rule that fires from minimal upward IS present, and one
    // that only fires at maximum is NOT. That is the rule-minimum semantics, and
    // it is the review a user will really see.
    render(<Harness useMock />);

    const review = await screen.findByRole('region', { name: 'redaction review' });
    expect(
      within(review).getAllByRole('group', { name: 'before and after redaction' }),
    ).toHaveLength(REDACTION_STEP_MOCK_EXPECTATIONS.standard.count);
    expect(
      within(review).getByText(REDACTION_STEP_MOCK_EXPECTATIONS.minimal.includedPath),
    ).toBeInTheDocument();
    expect(
      within(review).getByText(REDACTION_STEP_MOCK_EXPECTATIONS.standard.includedEmail),
    ).toBeInTheDocument();
    expect(
      within(review).queryByText(REDACTION_STEP_MOCK_EXPECTATIONS.maximum.includedRemote),
    ).not.toBeInTheDocument();
  });

  it('marks an explicitly kept match as content that will be sent', async () => {
    render(<Harness useMock />);
    await screen.findByRole('region', { name: 'redaction review' });

    const keepToggles = screen.getAllByRole('button', { name: 'keep' });
    expect(keepToggles.length).toBeGreaterThan(0);
    expect(screen.queryByText('will be sent')).not.toBeInTheDocument();

    await userEvent.click(keepToggles[0]);
    await waitFor(() => expect(screen.getByText('will be sent')).toBeInTheDocument());
    expect(screen.getByRole('button', { name: 'revert' })).toHaveAttribute(
      'aria-pressed',
      'true',
    );
    expect(screen.getByText(/kept un-redacted/)).toBeInTheDocument();
  });

  it('says how many parts peasant can’t read are left out', async () => {
    fetchPreview.mockResolvedValue([REDACTION_STEP_MATCH]);
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({ retainedUnknown: [{}, {}] })));
    render(<Harness multiple />);
    expect(await screen.findByText(unreadPartsLine([2, 2])!)).toBeInTheDocument();
  });

  it('shows the review while the parts are counted, and waits with next', async () => {
    fetchPreview.mockResolvedValue([REDACTION_STEP_MATCH]);
    let settle: (response: Response) => void = () => {};
    vi.stubGlobal('fetch', vi.fn(() => new Promise<Response>((done) => { settle = done; })));
    render(<Harness />);
    expect(await screen.findByText(REDACTION_STEP_MATCH.originalText)).toBeInTheDocument();
    expect(screen.getByText(unreadPartsLine([UnreadPartsCounting])!)).toBeInTheDocument();
    const next = screen.getByRole('button', { name: RedactionStepLabels.Next });
    expect(next).toBeDisabled();
    settle(new Response('no', { status: 500 }));
    expect(await screen.findByText(unreadPartsLine([null])!)).toBeInTheDocument();
    expect(next).toBeEnabled();
  });

  it('reuses a completed scan after leaving and returning to the step', async () => {
    fetchPreview.mockResolvedValue([REDACTION_STEP_MATCH]);
    render(<Harness />);

    await screen.findByRole('region', { name: 'redaction review' });
    expect(fetchPreview).toHaveBeenCalledTimes(1);

    await userEvent.click(screen.getByRole('button', { name: 'toggle redaction step' }));
    expect(screen.queryByRole('region', { name: 'redaction review' })).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'toggle redaction step' }));

    await screen.findByRole('region', { name: 'redaction review' });
    expect(fetchPreview).toHaveBeenCalledTimes(1);
  });

  it('completes every selected session when progress updates the lifted cache', async () => {
    fetchPreview.mockResolvedValue([REDACTION_STEP_MATCH]);
    render(<Harness multiple />);

    await screen.findByRole('region', { name: 'redaction review' });
    expect(fetchPreview).toHaveBeenCalledTimes(2);
    expect(fetchPreview).toHaveBeenCalledWith(REDACTION_STEP_SESSION.id, DEFAULT_REDACTION_LEVEL);
    expect(fetchPreview).toHaveBeenCalledWith(
      REDACTION_STEP_SECOND_SESSION.id,
      DEFAULT_REDACTION_LEVEL,
    );
  });

  it('keeps exact scan content separate by session and restores it from cache', async () => {
    // The cache key is (level, session), and with one offered level the axis that
    // still varies - and still has to stay separate - is the session. This used to
    // walk the level selector; two of those levels are no longer offered, so it
    // walks sessions instead. The property is the same one that matters: one
    // session's findings must never be shown under another's, and a remount must
    // restore each from cache rather than rescanning.
    fetchPreview.mockImplementation((sessionID) =>
      sessionID === REDACTION_STEP_SESSION.id
        ? Promise.resolve([REDACTION_STEP_MATCH])
        : Promise.resolve([REDACTION_STEP_STANDARD_MATCH]),
    );
    render(<Harness multiple />);
    const user = userEvent.setup();

    const review = await screen.findByRole('region', { name: 'redaction review' });
    // Both sessions' exact content is present, and each came from its own scan.
    expect(within(review).getByText(REDACTION_STEP_MATCH.originalText)).toBeInTheDocument();
    expect(
      within(review).getByText(REDACTION_STEP_STANDARD_MATCH.originalText),
    ).toBeInTheDocument();
    await waitFor(() => expect(fetchPreview).toHaveBeenCalledTimes(2));
    expect(fetchPreview).toHaveBeenCalledWith(
      REDACTION_STEP_SESSION.id,
      DEFAULT_REDACTION_LEVEL,
    );
    expect(fetchPreview).toHaveBeenCalledWith(
      REDACTION_STEP_SECOND_SESSION.id,
      DEFAULT_REDACTION_LEVEL,
    );

    // A remount reads the lifted cache instead of repeating the expensive work.
    await user.click(screen.getByRole('button', { name: 'toggle redaction step' }));
    await user.click(screen.getByRole('button', { name: 'toggle redaction step' }));

    const restored = await screen.findByRole('region', { name: 'redaction review' });
    expect(within(restored).getByText(REDACTION_STEP_MATCH.originalText)).toBeInTheDocument();
    expect(
      within(restored).getByText(REDACTION_STEP_STANDARD_MATCH.originalText),
    ).toBeInTheDocument();
    expect(fetchPreview).toHaveBeenCalledTimes(2);
  });

  it('never renders an all-clear while a scan is still in flight', async () => {
    // The step has no truthful idle state, so an unsettled scan must not render as
    // a clean review. This used to reach the in-flight state by switching to an
    // unscanned level; with one offered level, Re-scan is the affordance that
    // re-opens it, and it is the one a user actually has.
    fetchPreview.mockResolvedValueOnce([REDACTION_STEP_MATCH]);
    render(<Harness />);
    await screen.findByRole('region', { name: 'redaction review' });

    fetchPreview.mockImplementationOnce(() => new Promise(() => {}));
    await userEvent.click(await screen.findByRole('button', { name: 'Re-scan' }));

    await waitFor(() =>
      expect(
        screen.queryByRole('region', { name: 'redaction review' }),
      ).not.toBeInTheDocument(),
    );
    expect(
      screen.queryByText(REDACTION_STEP_FAILURE_EXPECTATIONS.forbiddenSafeCopy),
    ).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'next: publish' })).toBeDisabled();
  });

  it('replaces the current cache entry with exact Re-scan content', async () => {
    fetchPreview
      .mockResolvedValueOnce([REDACTION_STEP_MATCH])
      .mockResolvedValueOnce([REDACTION_STEP_REFRESHED_MATCH]);
    render(<Harness />);

    const review = await screen.findByRole('region', { name: 'redaction review' });
    expect(within(review).getByText(REDACTION_STEP_MATCH.originalText)).toBeInTheDocument();
    expect(fetchPreview).toHaveBeenCalledTimes(1);

    await userEvent.click(await screen.findByRole('button', { name: 'Re-scan' }));
    expect(
      await screen.findByText(REDACTION_STEP_REFRESHED_MATCH.originalText),
    ).toBeInTheDocument();
    const refreshedReview = await screen.findByRole('region', { name: 'redaction review' });
    expect(
      within(refreshedReview).getByText(REDACTION_STEP_REFRESHED_MATCH.redactedReplacement),
    ).toBeInTheDocument();
    expect(
      within(refreshedReview).queryByText(REDACTION_STEP_MATCH.originalText),
    ).not.toBeInTheDocument();
    expect(fetchPreview).toHaveBeenCalledTimes(2);
    expect(fetchPreview).toHaveBeenNthCalledWith(
      1,
      REDACTION_STEP_SESSION.id,
      DEFAULT_REDACTION_LEVEL,
    );
    expect(fetchPreview).toHaveBeenNthCalledWith(
      2,
      REDACTION_STEP_SESSION.id,
      DEFAULT_REDACTION_LEVEL,
    );
  });

  it('preserves an honest scan failure after leaving and returning', async () => {
    fetchPreview.mockRejectedValue(new Error(REDACTION_STEP_SCAN_FAILURE));
    render(<Harness />);

    expect(await screen.findByRole('alert')).toHaveTextContent(REDACTION_STEP_SCAN_FAILURE);
    expect(
      screen.getByRole('progressbar', {
        name: REDACTION_STEP_FAILURE_EXPECTATIONS.allFailure.scannedLabel,
      }),
    ).toBeInTheDocument();
    expect(
      screen.getByText(REDACTION_STEP_FAILURE_EXPECTATIONS.allFailure.progressText),
    ).toBeInTheDocument();
    expect(
      screen.getByText(REDACTION_STEP_FAILURE_EXPECTATIONS.allFailure.incompleteTitle),
    ).toBeInTheDocument();
    expect(
      screen.queryByText(REDACTION_STEP_FAILURE_EXPECTATIONS.forbiddenSafeCopy),
    ).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'next: publish' })).toBeDisabled();
    expect(fetchPreview).toHaveBeenCalledTimes(1);

    await userEvent.click(screen.getByRole('button', { name: 'toggle redaction step' }));
    await userEvent.click(screen.getByRole('button', { name: 'toggle redaction step' }));

    expect(await screen.findByRole('alert')).toHaveTextContent(REDACTION_STEP_SCAN_FAILURE);
    expect(
      screen.getByRole('progressbar', {
        name: REDACTION_STEP_FAILURE_EXPECTATIONS.allFailure.scannedLabel,
      }),
    ).toBeInTheDocument();
    expect(
      screen.queryByText(REDACTION_STEP_FAILURE_EXPECTATIONS.forbiddenSafeCopy),
    ).not.toBeInTheDocument();
    expect(fetchPreview).toHaveBeenCalledTimes(1);
  });

  it('caches an unknown-item category failure and keeps Continue disabled', async () => {
    fetchPreview.mockRejectedValue(new Error(REDACTION_PREVIEW_UNKNOWN_ITEM_ERROR));
    render(<Harness />);

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'redaction preview category "LOCATION" is not recognized',
    );
    expect(screen.getByRole('button', { name: 'next: publish' })).toBeDisabled();
    expect(fetchPreview).toHaveBeenCalledTimes(1);

    await userEvent.click(screen.getByRole('button', { name: 'toggle redaction step' }));
    await userEvent.click(screen.getByRole('button', { name: 'toggle redaction step' }));

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'the preview cannot safely classify this finding, so sharing remains blocked',
    );
    expect(screen.getByRole('button', { name: 'next: publish' })).toBeDisabled();
    expect(fetchPreview).toHaveBeenCalledTimes(1);
  });

  it('recovers from a failed scan by re-scanning rather than by weakening the level', async () => {
    // The failure bridge offers no level selector. Recovery keeps the configured
    // policy and re-scans, rather than weakening protection after a transient
    // failure; the honest failure persists until that scan succeeds.
    const { recovery } = REDACTION_STEP_FAILURE_EXPECTATIONS;
    fetchPreview.mockRejectedValueOnce(new Error(REDACTION_STEP_SCAN_FAILURE));
    render(<Harness />);

    expect(await screen.findByRole('alert')).toHaveTextContent(REDACTION_STEP_SCAN_FAILURE);
    expect(screen.queryByRole('group', { name: 'redaction level' })).not.toBeInTheDocument();
    expect(screen.queryByText('standard', { exact: true })).not.toBeInTheDocument();
    expect(
      screen.queryByText(REDACTION_STEP_FAILURE_EXPECTATIONS.forbiddenSafeCopy),
    ).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'next: publish' })).toBeDisabled();

    fetchPreview.mockResolvedValueOnce([REDACTION_STEP_STANDARD_MATCH]);
    await userEvent.click(await screen.findByRole('button', { name: recovery.recoveryLevel }));

    const review = await screen.findByRole('region', { name: 'redaction review' });
    expect(
      within(review).getByText(REDACTION_STEP_STANDARD_MATCH.originalText),
    ).toBeInTheDocument();
    expect(
      within(review).getByText(REDACTION_STEP_STANDARD_MATCH.redactedReplacement),
    ).toBeInTheDocument();
    // Every scan ran at the offered level: recovery never reached for a weaker one.
    expect(fetchPreview).toHaveBeenCalledTimes(recovery.calls.length);
    for (const call of fetchPreview.mock.calls) {
      expect(call[1]).toBe(DEFAULT_REDACTION_LEVEL);
    }
  });

  it('keeps mixed success and failure truthful across remounts', async () => {
    fetchPreview.mockImplementation((sessionID) =>
      sessionID === REDACTION_STEP_SESSION.id
        ? Promise.resolve([REDACTION_STEP_MATCH])
        : Promise.reject(new Error(REDACTION_STEP_SCAN_FAILURE)),
    );
    render(<Harness multiple />);

    let review = await screen.findByRole('region', { name: 'redaction review' });
    expect(within(review).getByText(REDACTION_STEP_MATCH.originalText)).toBeInTheDocument();
    expect(within(review).getByRole('alert')).toHaveTextContent(REDACTION_STEP_SCAN_FAILURE);
    expect(
      within(review).getByRole('progressbar', {
        name: REDACTION_STEP_FAILURE_EXPECTATIONS.mixed.scannedLabel,
      }),
    ).toBeInTheDocument();
    expect(
      within(review).getByText(REDACTION_STEP_FAILURE_EXPECTATIONS.mixed.progressText),
    ).toBeInTheDocument();
    expect(
      within(review).queryByText(REDACTION_STEP_FAILURE_EXPECTATIONS.forbiddenSafeCopy),
    ).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'next: publish' })).toBeDisabled();
    expect(fetchPreview).toHaveBeenCalledTimes(2);

    await userEvent.click(screen.getByRole('button', { name: 'toggle redaction step' }));
    await userEvent.click(screen.getByRole('button', { name: 'toggle redaction step' }));

    review = await screen.findByRole('region', { name: 'redaction review' });
    expect(within(review).getByText(REDACTION_STEP_MATCH.originalText)).toBeInTheDocument();
    expect(within(review).getByRole('alert')).toHaveTextContent(REDACTION_STEP_SCAN_FAILURE);
    expect(
      within(review).getByRole('progressbar', {
        name: REDACTION_STEP_FAILURE_EXPECTATIONS.mixed.scannedLabel,
      }),
    ).toBeInTheDocument();
    expect(fetchPreview).toHaveBeenCalledTimes(2);
  });

  describe('words a failed scan as the publish popup does', () => {
    it.each(SCAN_REFUSAL_CASES.map((row) => [row.name, row] as const))('%s', async (_name, row) => {
      fetchPreview.mockRejectedValue(new RedactionScanError(refusedScanFailure(row.body)));
      const latest: { footer: ShareFooterActions | null } = { footer: null };
      render(<Harness onActions={(next) => { latest.footer = next; }} />);
      const alert = await screen.findByRole('alert');
      // The alert shows the line and nothing beside it: a reason the line
      // does not say waits behind details, as it does in the popup.
      const shown = shownOutsideDetails(alert);
      expect(shown).toBe(`redaction scan incomplete${row.line}`);
      for (const fragment of serverRefusals.neverInALine) expect(shown.toLowerCase()).not.toContain(fragment.toLowerCase());
      const details = alert.querySelector('details');
      if (row.lineSaysAll) expect(details).toBeNull();
      else expect(details?.querySelector('p')?.textContent).toBe(row.message);
      // A failure no scan can change offers no re-scan.
      const retryable = row.retryable;
      const { footer } = latest;
      expect(footer?.secondary != null).toBe(retryable);
      expect(footer?.primary?.disabled).toBe(true);
      expect(footer?.primary?.title).toBe(retryable
        ? 'Re-scan the failed sessions before continuing'
        : 'Go back and leave out the session that cannot be published');
    });

    it('keeps a reason the line does not say behind details beside a mixed review', async () => {
      const refused = clientFailures.cases.find((row) => row.name === 'online-service-reason');
      if (refused?.refused == null) throw new Error('the client fixture names online-service-reason');
      fetchPreview.mockImplementation((sessionID) =>
        sessionID === REDACTION_STEP_SESSION.id
          ? Promise.resolve([REDACTION_STEP_MATCH])
          : Promise.reject(new RedactionScanError(refusedScanFailure(refused.refused?.body ?? ''))),
      );
      const { container } = render(<Harness multiple />);
      const alert = await screen.findByRole('alert');
      expect(alert).toHaveTextContent(refused.line);
      expect(alert.textContent).not.toContain(refused.message);
      expect(container.querySelector('details p')?.textContent).toBe(refused.message);
    });

    it('says how to run a check again when the app stopped answering', async () => {
      const failure = unreachableScanFailure();
      fetchPreview.mockRejectedValue(new RedactionScanError(failure));
      render(<Harness />);
      expect(await screen.findByRole('alert')).toHaveTextContent(`${failure.line}`);
      expect(failure.line).toContain('make sure peasant web is running, then re-scan.');
    });
  });
});
