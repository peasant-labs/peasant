import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, it } from 'vitest';
import YAML from 'yaml';
import { buildGitHubIssueUrl, DEFAULT_REPO_ISSUES_URL, MAX_ISSUE_URL_LENGTH } from './issueUrl';
import { ALL_FEEDBACK_KINDS, IssueFormFieldId, type IssueDraftInput } from './types';

interface AttachmentRow {
  readonly page?: string;
  readonly element?: string;
  readonly route?: string;
  readonly note?: string;
  readonly snippet?: string;
  readonly section?: string;
}
interface Case {
  readonly name: string;
  readonly maxLength?: number;
  readonly input: {
    readonly kind: string;
    readonly title: string;
    readonly description: string;
    /** Writes the description this many times over. */
    readonly repeat?: number;
    readonly route?: string;
    readonly attachments?: AttachmentRow[];
  };
  readonly expect: {
    readonly truncated: boolean;
    readonly template?: string;
    readonly title?: string;
    readonly details?: string | null;
    readonly environment?: string | null;
    readonly added?: string;
    readonly has?: string[];
    readonly lacks?: string[];
    readonly environmentHas?: string[];
    readonly environmentLacks?: string[];
  };
}
const CASES_PATH = 'src/lib/feedback/testdata/issue_url_cases.yaml';
const fixture = YAML.parse(readFileSync(resolve(process.cwd(), CASES_PATH), 'utf8')) as { requiredNames: string[]; cases: Case[] };

function draft({ input }: Case): IssueDraftInput {
  const kind = ALL_FEEDBACK_KINDS.find((candidate) => candidate.wire === input.kind);
  if (kind === undefined) throw new Error(`unknown kind ${input.kind}`);
  return {
    kind,
    stamp: '20261223-143205',
    title: input.title,
    description: input.description.repeat(input.repeat ?? 1),
    attachments: (input.attachments ?? []).map((row, index) => ({
      route: row.page ?? row.route ?? input.route ?? '/projects',
      note: row.note ?? '',
      element:
        row.element === undefined
          ? null
          : {
              id: index + 1,
              name: row.element,
              label: 'div',
              selector: '#target',
              section: row.section ?? '',
              textSnippet: row.snippet ?? '',
              box: { top: 10, left: 20, width: 100, height: 40 },
            },
    })),
    context: {
      route: input.route ?? '/projects',
      viewport: { width: 1440, height: 900 },
      theme: 'dark',
      appVersion: '0.14.2',
      userAgent: 'test browser',
    },
  };
}

describe('feedback issue link', () => {
  it('retains the named cases', () => {
    expect(fixture.cases.map((row) => row.name)).toEqual(fixture.requiredNames);
  });
  it.each(fixture.cases)('$name', (row) => {
    const limit = row.maxLength ?? MAX_ISSUE_URL_LENGTH;
    const result = buildGitHubIssueUrl(draft(row), DEFAULT_REPO_ISSUES_URL, limit);
    expect(result.url.length).toBeLessThanOrEqual(limit);
    expect(result.truncated).toBe(row.expect.truncated);

    const link = new URL(result.url);
    expect(`${link.origin}${link.pathname}`).toBe(DEFAULT_REPO_ISSUES_URL);
    const details = link.searchParams.get(IssueFormFieldId.Details.wire);
    const environment = link.searchParams.get(IssueFormFieldId.Environment.wire);
    // GitHub puts a linked value back over a pasted screenshot, so this field is never linked.
    expect(link.searchParams.has(IssueFormFieldId.Screenshots.wire)).toBe(false);
    if (!result.truncated) {
      // What the review screen shows is what the link carries.
      expect([details, environment]).toEqual([result.details, result.environment]);
    }

    const { expect: want } = row;
    if (want.template !== undefined) expect(link.searchParams.get('template')).toBe(want.template);
    if (want.title !== undefined) expect(link.searchParams.get('title')).toBe(want.title);
    if (want.details !== undefined) expect(details).toBe(want.details);
    if (want.environment !== undefined) expect(environment).toBe(want.environment);
    if (want.added !== undefined) expect(result.added).toBe(want.added);
    for (const part of want.has ?? []) expect(details).toContain(part);
    for (const part of want.lacks ?? []) expect(details).not.toContain(part);
    for (const part of want.environmentHas ?? []) expect(environment).toContain(part);
    for (const part of want.environmentLacks ?? []) expect(environment).not.toContain(part);
  });
});
