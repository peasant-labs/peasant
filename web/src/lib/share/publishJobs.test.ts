import { describe, expect, it } from 'vitest';
import YAML from 'yaml';
import { zLocalPublicationsResponse, zSyncJobsResponse, type LocalPublication, type SyncJob } from '@peasant-labs/schema';
import { PublishStepState } from '@peasant-labs/fairtrade/ui';
import { PublishJobState } from '@/lib/ft-ui';
import source from './testdata/publish_jobs.yaml?raw';
import { endedView, publishSteps, runningView } from './publishJobs';

interface Publication { published?: string; failed?: string; message?: string }
interface Fixture {
  requiredNames: { running: string[]; steps: string[]; ended: string[] };
  running: { name: string; job: object; line: string; progress?: { done: number; total: number } }[];
  steps: { name: string; job?: object; answered?: boolean; hidden?: number; adds?: string[]; removes?: string[]; automatic?: boolean; left?: string; refused?: string; rows: [string, string][]; active?: { aside?: string; start?: string; end?: string; progress?: object } }[];
  ended: { name: string; step: string; collectives?: boolean; cancelled?: boolean; before: Publication | null; after: Publication | null; state: string; line: string }[];
}
const fixture = YAML.parse(source) as Fixture;

const at = (clock: string) => `2026-02-24T${clock}:00Z`;
const jobOf = (job: object): SyncJob => zSyncJobsResponse.parse({ jobs: [{ sessionId: 'sess-1', ...job }] }).jobs[0];

/** Through the wire decoder, so a case the server cannot send does not pass. */
function publicationOf(entry: Publication | null): LocalPublication | null {
  if (!entry) return null;
  return zLocalPublicationsResponse.parse({ publications: [{
    sessionId: 'sess-1', autoPublish: false, outsideSelection: false, state: entry.published ? 'published' : 'unpublished',
    ...(entry.published ? { publishedAt: at(entry.published), transcriptId: 'aaaaaaaa-aaaa-4aaa-8aaa-000000000001', transcriptUrl: 'https://online.example.test/t1' } : {}),
    ...(entry.failed ? { lastAttempt: { attemptedAt: at(entry.failed), message: entry.message } } : {}),
  }] }).publications[0];
}

describe('what the list says of a publish', () => {
  it('names its fixture cases', () => {
    expect({ running: fixture.running.map(({ name }) => name), steps: fixture.steps.map(({ name }) => name), ended: fixture.ended.map(({ name }) => name) }).toEqual(fixture.requiredNames);
  });

  it.each(fixture.running)('running: $name', ({ job, line, progress }) => {
    const view = runningView(jobOf(job));
    expect({ state: view.state.wire, line: view.line, progress: view.progress }).toEqual({ state: PublishJobState.Active.wire, line, progress });
  });

  it.each(fixture.steps)('steps: $name', ({ job, answered, hidden, adds, removes, automatic, left, refused, rows, active }) => {
    const steps = publishSteps({ job: job && jobOf(job), answered: answered === true, hidden, adds: adds ?? [], removes: removes ?? [], automatic: automatic === true, left, refused });
    const wire = (state: unknown) => (state as { wire: string }).wire;
    expect(steps.map((step) => [wire(step.state), step.label])).toEqual(rows);
    const { aside, facts, progress } = steps.find((step) => step.state === PublishStepState.Active)!;
    expect({ aside, start: facts?.start, end: facts?.end, progress }).toEqual({ aside: active?.aside, start: active?.start, end: active?.end, progress: active?.progress });
  });

  it.each(fixture.ended)('ended: $name', ({ step, collectives, before, after, cancelled, state, line }) => {
    const job = jobOf({ step, ...(collectives ? { collectives: { add: ['11111111-1111-4111-8111-111111111111'] } } : {}) });
    const view = endedView({ job, before: publicationOf(before), after: publicationOf(after), cancelled: cancelled === true });
    expect({ state: view.state.wire, line: view.line }).toEqual({ state, line });
  });
});
