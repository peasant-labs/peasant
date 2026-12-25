import { afterEach, describe, expect, it, vi } from 'vitest';
import type { FeedbackControl } from '@/components/feedback/FeedbackProvider';
import { PublishProvider } from '@/contexts/PublishContext';
import { loadCases } from '@/test/fixtures/kickstart';
import { playCase, teardown } from '@/test/kickstartHarness';
import { ShareWizardClient } from './ShareWizardClient';

const feedback = vi.hoisted(() => ({ control: null as FeedbackControl | null }));
vi.mock('@/components/feedback/FeedbackProvider', () => ({ useFeedbackControl: () => feedback.control }));
vi.mock('next/navigation', () => ({ useSearchParams: () => new URLSearchParams() }));

const CASES = 'src/app/share/testdata/share_states.yaml';

/** The publish page before it has a list, with the HTTP boundary scripted from the fixture. */
describe('the publish page without a list', () => {
  afterEach(teardown);
  for (const entry of loadCases(CASES)) {
    it(entry.name, async () => {
      const toggle = vi.fn();
      feedback.control = entry.feedback === true ? { open: false, toggle } : null;
      await playCase(entry, <PublishProvider><ShareWizardClient /></PublishProvider>, ['feedback']);
      const reports = (entry.steps as { click?: string }[]).filter((step) => step.click !== undefined);
      expect(toggle).toHaveBeenCalledTimes(reports.length);
    });
  }
});
