import { describe, it, expect, afterEach } from 'vitest';
import { render, screen, cleanup, fireEvent, within } from '@testing-library/react';
import { Harness } from '@peasant-labs/schema';
import type { SessionSummary } from '@/types/messages';
import type { ProjectHash } from '@/lib/navigation/projectRoutes';
import { AllSessions } from './AllSessions';
import { ArtifactIdentityTestId } from '@/lib/identity/ArtifactIdentityLine';
import { listedOwnerCases, unlistedOwnerCases } from '@/test/fixtures/localOwner';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { parse } from 'yaml';

/** A syntactically valid ProjectHash (64 chars) — parseProjectHash rejects
 *  anything shorter, which is what makes a row unopenable. */
function hash(seed: string): ProjectHash {
  return seed.repeat(64).slice(0, 64) as ProjectHash;
}

function session(over: Partial<SessionSummary> = {}): SessionSummary {
  return {
    id: 'e5773272aaaa',
    harness: Harness.ClaudeCode,
    startTime: '2026-08-12T14:20:00.000Z',
    durationMins: 1,
    toolCallCount: 0,
    totalTokens: 28_600,
    turnCount: 4,
    project: 'tmp',
    projectHash: hash('a'),
    ...over,
  } as SessionSummary;
}

const tokenCases = (parse(readFileSync(resolve('src/lib/sessions/testdata/token_counts.yaml'), 'utf8')) as {
  cases: { name: string; totalTokens: number; cell: string; named: boolean }[];
}).cases;
const REQUIRED_TOKEN_CASES = ['a session with tokens', 'a harness that reports none'];

describe('AllSessions', () => {
  it('reads every token case', () => {
    expect(tokenCases.map((entry) => entry.name)).toEqual(REQUIRED_TOKEN_CASES);
  });

  afterEach(cleanup);

  it('opens the session viewer for a row with a project hash', () => {
    render(<AllSessions sessions={[session()]} />);
    const link = screen.getByRole('link', { name: /Open session e5773272/ });
    expect(link).toHaveAttribute('href', `/projects/${hash('a')}/e5773272aaaa`);
  });

  it('renders a session with no project hash as static text, not a broken link', () => {
    render(<AllSessions sessions={[session({ projectHash: undefined, project: undefined })]} />);
    expect(screen.queryByRole('link')).not.toBeInTheDocument();
    expect(screen.getByLabelText(/no project recorded, not openable/)).toBeInTheDocument();
  });

  it('names a project by its owner and name, and keeps the whole address in the tooltip', () => {
    render(<AllSessions sessions={[session({ project: 'github.com:example-org/garden-app' })]} />);
    expect(screen.getByText('example-org/garden-app')).toHaveAttribute('title', 'github.com:example-org/garden-app');
  });

  it('filters by project, harness, and the visible short id', () => {
    const sessions = [
      session({ id: 'aaaa1111zzzz', project: 'peasant', projectHash: hash('b') }),
      session({ id: 'bbbb2222zzzz', project: 'village', projectHash: hash('c') }),
    ];
    render(<AllSessions sessions={sessions} />);
    const box = screen.getByLabelText('search sessions');

    fireEvent.change(box, { target: { value: 'village' } });
    expect(screen.queryByText('aaaa1111')).not.toBeInTheDocument();
    expect(screen.getByText('bbbb2222')).toBeInTheDocument();

    fireEvent.change(box, { target: { value: 'aaaa1111' } });
    expect(screen.getByText('aaaa1111')).toBeInTheDocument();
    expect(screen.queryByText('bbbb2222')).not.toBeInTheDocument();

    // Harness matches every row here, so both come back.
    fireEvent.change(box, { target: { value: 'claude' } });
    expect(screen.getByText('aaaa1111')).toBeInTheDocument();
    expect(screen.getByText('bbbb2222')).toBeInTheDocument();
  });

  it('shows the stored preview when there is one, and the id when there is not', () => {
    const sessions = [
      session({ id: 'titled00zzzz', projectHash: hash('b'), preview: 'refactor the ingest pipeline' }),
      session({ id: 'untitled0zzz', projectHash: hash('c') }),
    ];
    render(<AllSessions sessions={sessions} />);
    expect(screen.getByText('refactor the ingest pipeline')).toBeInTheDocument();
    // No preview stored for the second session, so it keeps its short id.
    expect(screen.getByText('untitled')).toBeInTheDocument();
  });

  it('finds a session by its stored preview', () => {
    const sessions = [
      session({ id: 'aaaa1111zzzz', projectHash: hash('b') }),
      session({ id: 'bbbb2222zzzz', projectHash: hash('c'), preview: 'fix the redaction gate' }),
    ];
    render(<AllSessions sessions={sessions} />);
    fireEvent.change(screen.getByLabelText('search sessions'), { target: { value: 'redaction' } });
    expect(screen.getByText('fix the redaction gate')).toBeInTheDocument();
    expect(screen.queryByText('aaaa1111')).not.toBeInTheDocument();
  });

  it('states plainly when a query matches nothing', () => {
    render(<AllSessions sessions={[session()]} />);
    fireEvent.change(screen.getByLabelText('search sessions'), {
      target: { value: 'nothing-matches-this' },
    });
    expect(screen.getByText(/no sessions match/)).toBeInTheDocument();
  });

  it('bounds rendered rows while searching the complete scope', () => {
    const fixture = parse(readFileSync(resolve('src/app/testdata/all-sessions-bounds.yaml'), 'utf8')) as {
      requiredNames: string[];
      cases: { name: string; total: number; maximum: number; matchIndex: number; query: string; notice: boolean; hidden: boolean }[];
    };
    const manifest = parse(readFileSync(resolve('src/app/testdata/all-sessions-bounds.manifest.yaml'), 'utf8')) as { requiredNames: string[] };
    expect(fixture.cases.map((row) => row.name).sort()).toEqual([...manifest.requiredNames].sort());
    expect(fixture.requiredNames.sort()).toEqual([...manifest.requiredNames].sort());
    for (const { total, maximum, matchIndex, query, notice, hidden } of fixture.cases) {
      const many = Array.from({ length: total }, (_, i) =>
        session({
          id: `id${String(i).padStart(6, '0')}`,
          projectHash: hash(String(i % 10)),
          project: i === matchIndex ? query : 'haystack',
        }),
      );
      render(<AllSessions sessions={many} />);

      expect(screen.getAllByRole('link')).toHaveLength(maximum);
      if (notice) expect(screen.getByRole('status')).toHaveTextContent(`showing the newest ${maximum} of ${total}`);
      else expect(screen.queryByRole('status')).not.toBeInTheDocument();
      if (hidden) expect(screen.queryByText(`id${String(matchIndex).padStart(6, '0')}`)).not.toBeInTheDocument();
      else expect(screen.getByText(`id${String(matchIndex).padStart(6, '0')}`)).toBeInTheDocument();

      fireEvent.change(screen.getByLabelText('search sessions'), { target: { value: query } });
      expect(screen.getByText(`id${String(matchIndex).padStart(6, '0')}`)).toBeInTheDocument();
      expect(screen.getAllByRole('link')).toHaveLength(1);
      expect(screen.queryByRole('status')).not.toBeInTheDocument();
      cleanup();
    }
  });

  it('shows the filtered count against the total while searching', () => {
    const sessions = [
      session({ id: 'aaaa1111zzzz', project: 'peasant', projectHash: hash('b') }),
      session({ id: 'bbbb2222zzzz', project: 'village', projectHash: hash('c') }),
    ];
    render(<AllSessions sessions={sessions} />);
    expect(screen.getByText('2 sessions')).toBeInTheDocument();

    fireEvent.change(screen.getByLabelText('search sessions'), { target: { value: 'village' } });
    expect(screen.getByText(/1 session of 2/)).toBeInTheDocument();
  });

  for (const testCase of listedOwnerCases) {
    it(`renders the projected owner: ${testCase.name}`, () => {
      render(<AllSessions sessions={[session({ owner: testCase.identity })]} />);
      const line = screen.getByTestId(ArtifactIdentityTestId.Owner.wire);
      expect(line).toHaveTextContent(testCase.ownerText);
      expect(line).toHaveAttribute('data-owner', testCase.ownerText);
    });
  }

  for (const testCase of unlistedOwnerCases) {
    it(`says nothing about an owner that is this computer: ${testCase.name}`, () => {
      render(<AllSessions sessions={[session({ owner: testCase.identity })]} />);
      expect(screen.queryByTestId(ArtifactIdentityTestId.Owner.wire)).not.toBeInTheDocument();
      expect(screen.getByRole('link', { name: /Open session/ })).not.toHaveAccessibleName(/owner/);
    });
  }

  for (const testCase of tokenCases) {
    it(`states a token count only when there is one: ${testCase.name}`, () => {
      render(<AllSessions sessions={[session({ totalTokens: testCase.totalTokens })]} />);
      expect(screen.getAllByRole('cell').at(-1)).toHaveTextContent(testCase.cell);
      const name = screen.getByRole('link', { name: /Open session/ }).getAttribute('aria-label') ?? '';
      expect(name.includes('tokens')).toBe(testCase.named);
    });
  }

  it('keeps the heading for screen readers where the page already shows it', () => {
    const { rerender } = render(<AllSessions sessions={[session()]} title="every session" titleShown={false} />);
    expect(screen.getByRole('heading', { name: 'every session' })).toHaveClass('sr-only');
    rerender(<AllSessions sessions={[session()]} title="sessions" />);
    expect(screen.getByRole('heading', { name: 'sessions' })).not.toHaveClass('sr-only');
  });

  it('renders no owner line when the server projected none', () => {
    render(<AllSessions sessions={[session()]} />);
    expect(screen.queryByTestId(ArtifactIdentityTestId.Owner.wire)).not.toBeInTheDocument();
  });

  it('renders nothing at all when there are no sessions', () => {
    const { container } = render(<AllSessions sessions={[]} />);
    expect(container).toBeEmptyDOMElement();
  });

  it('orders newest first', () => {
    const sessions = [
      session({ id: 'older0000000', startTime: '2026-08-01T10:00:00.000Z', projectHash: hash('b') }),
      session({ id: 'newer0000000', startTime: '2026-08-20T10:00:00.000Z', projectHash: hash('c') }),
    ];
    render(<AllSessions sessions={sessions} />);
    const links = screen.getAllByRole('link');
    expect(within(links[0]).getByText('newer000')).toBeInTheDocument();
  });
});
