import { readdirSync, readFileSync } from 'node:fs';
import { basename, dirname, relative, resolve } from 'node:path';
import { useState } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import {
  ChangeBinding,
  ChannelTopic,
  DiffLineKind,
  Harness,
  LocalKickstartPreviewContinuation,
  LocalPublicationState,
  LocalSyncPublicationFilter,
  PageSize,
  RedactionCategoryLabel,
  Role,
  SyncStatus,
} from '@peasant-labs/schema';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import { SelectionNodeState } from '@peasant-labs/fairtrade/ui';
import {
  parseStrictYAML,
  requireExactRequiredFields,
  requireRecord,
  requireUniqueNames,
} from '@/test/strictYaml';
import { FEEDBACK_MASK_ATTRIBUTE, isInsideMaskedElement } from '@/lib/feedback/masking';
import { ALL_MASK_CATEGORIES, MaskCategory, MaskMode } from '@/lib/feedback/types';
import { SelectionNodeKind } from '@/lib/ft-ui';
import { KickstartDiffLineType, KickstartFieldKind, KickstartLineKind } from '@/lib/kickstart/values';
import { parseTranscriptRouteQuery, type ProjectHash } from '@/lib/navigation/projectRoutes';
import { PublishProvider } from '@/contexts/PublishContext';
import { DEFAULT_REDACTION_LEVEL } from '@/lib/share/redactions';
import { buildFrame } from '@/test/fixtures/sourcePreviewStream';
import { REDACTION_STEP_MATCH, REDACTION_STEP_SESSION } from '@/test/fixtures/redaction-step';
import { strikeMountedWebFixture } from '@/test/fixtures/strikeMountedWeb';
import { makeCommitRef, makeSession as makeMapSession, makeTask, NODE_DETAIL, PROJECT_HASH as MAP_PROJECT_HASH } from '@/app/map/lib/test-fixtures';
import { CHANGE_DETAIL_PAYLOAD, REVIEW_LIST_PAYLOAD } from '@/app/review/[[...segments]]/test-fixtures';
import type { SessionPullRequest } from '@/lib/api/session-extras';
import type { LocalSessionListItem } from '@/lib/api/grouped';

// -- External environment / transport mocks (never mock subjects under test) --

const envState = vi.hoisted(() => ({
  searchParams: new URLSearchParams(),
  pathname: `/projects/${'a'.repeat(64)}/sess-1`,
  wsChannel: (_sub: unknown): unknown => ({ sessions: [] }),
  previewListener: null as ((event: unknown) => void) | null,
  previewLines: [] as string[],
}));

vi.mock('next/navigation', () => ({
  useRouter: () => ({ push: vi.fn(), replace: vi.fn() }),
  usePathname: () => envState.pathname,
  useSearchParams: () => envState.searchParams,
}));

vi.mock('@/hooks/useTheme', () => ({
  useTheme: () => ({ theme: 'dark', setTheme: vi.fn(), toggle: vi.fn() }),
}));

vi.mock('@/contexts/ServerCapabilitiesContext', () => ({
  useServerCapabilities: () => ({
    status: 'ready',
    capabilities: new Set<string>(),
  }),
}));

const previewTransport = {
  connected: true,
  send: (command: { op?: string; requestId?: string }) => {
    const requestId = command.requestId ?? '1';
    const spec = {
      setupSession: 'setup-1',
      sessionId: '0f5e6b1c-1111-4222-8333-944455556666',
      captureId: 'AAAAAAAAAAAAAAAAAAAAAA',
      revision: '1',
      segments: [[{ role: Role.User, text: envState.previewLines[0] ?? 'Streamed raw user prompt' }]],
    };
    queueMicrotask(() => {
      const listener = envState.previewListener;
      if (!listener) return;
      listener(buildFrame(spec, { opened: true }, { requestId, seq: 0, loaded: 0 }).data);
      listener(
        buildFrame(
          spec,
          { segment: 0, final: LocalKickstartPreviewContinuation.End },
          { requestId, seq: 1, loaded: 1 },
        ).data,
      );
    });
    return true;
  },
  listen: (fn: (event: unknown) => void) => {
    envState.previewListener = fn;
    return () => {
      if (envState.previewListener === fn) envState.previewListener = null;
    };
  },
  abandon: vi.fn(),
};

vi.mock('@/contexts/WebSocketContext', () => ({
  useChannel: (sub: unknown) => ({
    data: envState.wsChannel(sub),
    connected: true,
    channelFault: null,
    connectionFault: null,
    refresh: vi.fn(),
  }),
  useKickstartPreviewTransport: () => previewTransport,
}));

vi.mock('@/lib/navigation/useProjectIdentity', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/lib/navigation/useProjectIdentity')>();
  return {
    ...actual,
    useProjectIdentity: (identity: string) => ({
      state: {
        phase: actual.ProjectIdentityPhase.Ready,
        requestedIdentity: identity,
        projectHash: identity as ProjectHash,
        label: 'alpha-project',
      },
      retry: () => {},
    }),
  };
});

vi.mock('@/components/session-detail/v2/lib/useEntryLabels', () => ({
  useEntryLabels: () => ({ entryTypes: [], labelsByEntry: new Map(), addLabel: vi.fn() }),
}));

vi.mock('@/lib/share/publishing', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/lib/share/publishing')>()),
  ...(await import('@/test/fixtures/publishingIdle')).PUBLISHING_IDLE,
}));

// -- Subjects under test -------------------------------------------------------

import { ExampleLines } from '@/components/kickstart/PrivacyStep';
import PreviewSlot, { PreviewSlotContent } from '@/components/kickstart/PreviewSlot';
import { SelectionStep } from '@/components/kickstart/SelectionStep';
import SessionPreview from '@/components/kickstart/SessionPreview';
import { ConfigDiff } from '@/components/kickstart/ConfigDiff';
import { RedactionDiffView } from '@/components/session-detail/RedactionDiffView';
import { RedactionStep } from '@/components/share/RedactionStep';
import { SessionPicker } from '@/components/share/SessionPicker';
import { HelperGroupTree } from '@/components/share/HelperGroupTree';
import { GroupedItemCell } from '@/components/sessions/GroupedSessionRows';
import { AllSessions } from '@/components/sessions/AllSessions';
import { RootSessionList } from '@/components/home/RootSessionList';
import { HomeColumn, HomeGroupBy } from '@/components/home/homeColumns';
import HomePage from '@/app/page';
import { CommandPalette, OPEN_COMMAND_PALETTE_EVENT } from '@/components/command/CommandPalette';
import { NodeRail, ProjectRail } from '@/app/map/[[...segments]]/MapRail';
import { ReviewSurface } from '@/app/review/[[...segments]]/ReviewSurface';
import { SessionDetailV2 } from '@/components/session-detail/v2/SessionDetailV2';
import { DetectedPullRequests } from '@/components/session-detail/v2/panels/DetectedPullRequests';
import { ChangeGraph } from '@/app/review/[[...segments]]/ChangeGraph';
import { DiffView as ReviewDiffView } from '@/app/review/[[...segments]]/DiffView';
import { ChangeDetail as LegacyChangeDetail } from '@/app/review/[[...segments]]/ChangeDetail';
import VisualHarnessPage from '@/app/dev/visual-harness/page';
import ChangesHarnessPage from '@/app/dev/changes-harness/page';

// -- Fixture loading -----------------------------------------------------------

const FIXTURE_PATH = 'src/components/feedback/testdata/mask_mount_points.yaml';
const SKIP_DIR_NAMES = new Set([basename(dirname(FIXTURE_PATH)), 'node_modules']);

const CATEGORY_BY_WIRE: Readonly<Record<string, MaskCategory>> = Object.fromEntries(
  ALL_MASK_CATEGORIES.map((category) => [category.wire, category]),
);

interface MountPointCase {
  readonly name: string;
  readonly component: string;
  readonly file: string;
  readonly category: MaskCategory;
  readonly expectedText: string;
}

function loadMountPointCases(): MountPointCase[] {
  const root = requireRecord(
    parseStrictYAML(readFileSync(resolve(process.cwd(), FIXTURE_PATH), 'utf8'), 'mask_mount_points'),
    'mask_mount_points',
  );
  requireExactRequiredFields(root, ['requiredNames', 'cases'], 'mask_mount_points');
  const requiredNames = root.requiredNames;
  if (
    !Array.isArray(requiredNames) ||
    requiredNames.length === 0 ||
    requiredNames.some((n) => typeof n !== 'string' || n.length === 0) ||
    new Set(requiredNames).size !== requiredNames.length
  ) {
    throw new Error('mask_mount_points.requiredNames must be unique non-empty strings');
  }
  if (!Array.isArray(root.cases) || root.cases.length === 0) {
    throw new Error('mask_mount_points.cases must be a non-empty array');
  }
  const rows = root.cases.map((row, index) => requireRecord(row, `mask_mount_points.cases[${index}]`));
  requireUniqueNames(rows, 'mask_mount_points.cases');

  const names = rows.map((row) => row.name as string);
  const missing = (requiredNames as string[]).filter((name) => !names.includes(name));
  const undeclared = names.filter((name) => !(requiredNames as string[]).includes(name));
  if (missing.length > 0 || undeclared.length > 0) {
    throw new Error(
      `mask_mount_points cases mismatch requiredNames (missing: ${missing.join(', ') || 'none'}; undeclared: ${undeclared.join(', ') || 'none'})`,
    );
  }

  return rows.map((row, index) => {
    requireExactRequiredFields(row, ['name', 'component', 'file', 'category', 'expectedText'], `mask_mount_points.cases[${index}]`);
    const category = typeof row.category === 'string' ? CATEGORY_BY_WIRE[row.category] : undefined;
    if (!category || typeof row.component !== 'string' || typeof row.file !== 'string' || typeof row.expectedText !== 'string') {
      throw new Error(`mask_mount_points.cases[${index}] has invalid field types`);
    }
    return {
      name: row.name as string,
      component: row.component,
      file: row.file,
      category,
      expectedText: row.expectedText,
    };
  });
}

const MOUNT_POINTS = loadMountPointCases();
const ALPHA_HASH = 'a'.repeat(64) as ProjectHash;

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function collectSourceFiles(dir: string): string[] {
  const entries = readdirSync(dir, { withFileTypes: true });
  const files: string[] = [];
  for (const entry of entries) {
    const full = resolve(dir, entry.name);
    if (entry.isDirectory()) {
      if (SKIP_DIR_NAMES.has(entry.name)) continue;
      files.push(...collectSourceFiles(full));
    } else if (
      /\.(ts|tsx)$/.test(entry.name) &&
      !/\.test\.(ts|tsx)$/.test(entry.name) &&
      !/\.stories\.(ts|tsx)$/.test(entry.name)
    ) {
      files.push(full);
    }
  }
  return files;
}

function assertMaskedWithCategory(el: Element, category: MaskCategory): void {
  const wrapper = el.closest(`[${FEEDBACK_MASK_ATTRIBUTE}="${category.wire}"]`);
  expect(wrapper).not.toBeNull();
  expect(isInsideMaskedElement(el, MaskMode.Masked)).toBe(true);
  expect(isInsideMaskedElement(el, MaskMode.Unmasked)).toBe(category === MaskCategory.SensitiveInputs);
}

type MountRenderer = (c: MountPointCase) => Promise<Element>;

const RENDERERS: Record<string, MountRenderer> = {
  'kickstart-privacy-example-lines': async (c) => {
    render(
      <ExampleLines
        label="preview lines"
        lines={[{ kind: KickstartLineKind.Text, text: c.expectedText }]}
      />,
    );
    return screen.getByText(c.expectedText);
  },

  'kickstart-preview-slot': async (c) => {
    render(
      <PreviewSlot content={PreviewSlotContent.Viewer}>
        <p>{c.expectedText}</p>
      </PreviewSlot>,
    );
    return screen.getByText(c.expectedText);
  },

  'kickstart-selection-tree': async (c) => {
    render(
      <SelectionStep
        field={{
          key: 'selection',
          kind: KickstartFieldKind.Tree,
          label: 'sessions to import',
          description: null,
          value: [],
          options: [],
          example: [],
          refusal: null,
        }}
        api={{
          session: null,
          opening: false,
          openError: null,
          scan: null,
          ingest: null,
          tree: {
            nodes: [
              {
                id: 'sess-node-1',
                kind: SelectionNodeKind.Session.wire,
                label: c.expectedText,
                state: SelectionNodeState.None.wire,
                locked: false,
              },
            ],
          },
          treeLoading: false,
          treeError: null,
          ending: null,
          overwritten: [],
          refusal: [],
          committing: false,
          commitError: null,
          importError: null,
          answerError: null,
          pending: 0,
          answer: vi.fn(async () => true),
          selectIds: vi.fn(async () => true),
          resolve: vi.fn(async () => true),
          answerConnect: vi.fn(async () => true),
          commit: vi.fn(async () => {}),
          rescan: vi.fn(async () => {}),
          reloadTree: vi.fn(async () => {}),
          importNow: vi.fn(async () => {}),
          reopen: vi.fn(async () => {}),
          dismissOverwritten: vi.fn(),
        }}
      />,
    );
    return screen.getByText(c.expectedText);
  },

  'kickstart-selection-preview': async (c) => {
    render(
      <SelectionStep
        field={{
          key: 'selection',
          kind: KickstartFieldKind.Tree,
          label: 'sessions to import',
          description: null,
          value: [],
          options: [],
          example: [],
          refusal: null,
        }}
        api={{
          session: null,
          opening: false,
          openError: null,
          scan: null,
          ingest: null,
          tree: { nodes: [] },
          treeLoading: false,
          treeError: null,
          ending: null,
          overwritten: [],
          refusal: [],
          committing: false,
          commitError: null,
          importError: null,
          answerError: null,
          pending: 0,
          answer: vi.fn(async () => true),
          selectIds: vi.fn(async () => true),
          resolve: vi.fn(async () => true),
          answerConnect: vi.fn(async () => true),
          commit: vi.fn(async () => {}),
          rescan: vi.fn(async () => {}),
          reloadTree: vi.fn(async () => {}),
          importNow: vi.fn(async () => {}),
          reopen: vi.fn(async () => {}),
          dismissOverwritten: vi.fn(),
        }}
      />,
    );
    return screen.getByText((text) => text.includes(c.expectedText));
  },

  'kickstart-session-preview': async (c) => {
    envState.previewLines = [c.expectedText];
    render(
      <SessionPreview
        sessionId="setup-1"
        nodeId="node-1"
        label="Raw preview title"
        scanGeneration={0}
      />,
    );
    const matches = await screen.findAllByText((text) => text.includes(c.expectedText));
    return matches[matches.length - 1];
  },

  'kickstart-config-diff': async (c) => {
    const { container } = render(
      <ConfigDiff
        diff={{
          file: 'config.yaml',
          truncated: false,
          hunks: [
            {
              header: '@@ -1,1 +1,1 @@',
              lines: [{ type: KickstartDiffLineType.Add, oldNo: null, newNo: 1, text: c.expectedText }],
            },
          ],
        }}
      />,
    );
    const details = container.querySelector('details');
    if (details) details.open = true;
    return screen.getByText(c.expectedText);
  },

  'redaction-diff-view-context': async (c) => {
    render(
      <RedactionDiffView
        initialRedactions={[
          {
            id: 'r-ctx',
            category: RedactionCategoryLabel.Credential,
            confidence: 99,
            lineNumber: 4,
            contextBefore: ['const a = 1;'],
            contextAfter: ['const b = 2;'],
            originalText: c.expectedText,
            redactedReplacement: '[REDACTED]',
            description: 'API token',
            status: 'pending',
          },
        ]}
      />,
    );
    const matches = screen.getAllByText(c.expectedText);
    return matches[0];
  },

  'redaction-diff-view-summary': async (c) => {
    render(
      <RedactionDiffView
        initialRedactions={[
          {
            id: 'r-sum',
            category: RedactionCategoryLabel.Credential,
            confidence: 99,
            lineNumber: 4,
            contextBefore: [],
            contextAfter: [],
            originalText: c.expectedText,
            redactedReplacement: '[REDACTED]',
            description: 'API token',
            status: 'pending',
          },
        ]}
      />,
    );
    const matches = screen.getAllByText(c.expectedText);
    return matches[matches.length - 1];
  },

  'share-redaction-review': async (c) => {
    const cache = new Map([
      [`${DEFAULT_REDACTION_LEVEL}:${REDACTION_STEP_SESSION.id}`, { status: 'success' as const, redactions: [REDACTION_STEP_MATCH] }],
    ]);
    const { container } = render(
      <RedactionStep
        sessions={[REDACTION_STEP_SESSION]}
        selectedIds={new Set([REDACTION_STEP_SESSION.id])}
        redactionLevel={DEFAULT_REDACTION_LEVEL}
        onLevelChange={() => {}}
        onNext={() => {}}
        onFooterActionsChange={() => {}}
        cache={cache}
        onCacheChange={() => {}}
      />,
    );
    const codeEl = await screen.findByText(c.expectedText);
    expect(container.querySelector('.rdx-code')).not.toBeNull();
    return codeEl;
  },

  'share-session-picker-title': async (c) => {
    render(
      <SessionPicker
        sessions={[
          {
            id: 'share-sess-1',
            provider: Harness.ClaudeCode,
            projectName: 'alpha-project',
            projectHash: ALPHA_HASH,
            hostSlug: 'local',
            startTime: '2026-08-12T00:00:00Z',
            durationMins: 5,
            totalTokens: 1200,
            conversationTurns: 3,
            model: 'claude',
            shareStatus: 'new',
            preview: c.expectedText,
            locationLabel: 'workspace',
            repositoryLocationId: 'loc-1',
            branch: 'main',
          },
        ]}
        selectedIds={new Set()}
        onSelectionChange={() => {}}
        onNext={() => {}}
        onFooterActionsChange={() => {}}
      />,
    );
    return screen.getByText(c.expectedText);
  },

  'share-helper-group-tree': async (c) => {
    const user = userEvent.setup();
    const view = render(
      <HelperGroupTree
        groups={[{ groupId: 'hg-1', helperThreadCount: 1, memberScope: 'scope-1' }]}
        selectedIds={new Set()}
        onMemberToggle={() => {}}
        loadMembers={async () => ({
          page: 1,
          perPage: PageSize.P25,
          total: 1,
          members: [
            {
              id: 'helper-1',
              title: c.expectedText,
              provider: Harness.ClaudeCode,
              turnCount: 2,
              inputSubmissionCount: 1,
              selectable: true,
              session: {
                id: 'helper-1',
                provider: Harness.ClaudeCode,
                projectName: 'alpha',
                projectHash: ALPHA_HASH,
                hostSlug: '',
                startTime: '2026-08-12T00:00:00Z',
                durationMins: 1,
                totalTokens: 100,
                conversationTurns: 2,
                model: '',
                shareStatus: 'new',
                preview: c.expectedText,
              },
            },
          ],
        })}
        onScopeExpired={() => {}}
        owner={<span>Owner session</span>}
      />,
    );
    const toggle = view.container.querySelector('button[aria-expanded]');
    expect(toggle).not.toBeNull();
    await user.click(toggle!);
    return screen.findByText(c.expectedText);
  },

  'grouped-sessions-helper-row': async (c) => {
    const item: LocalSessionListItem = {
      kind: 'transcript',
      transcript: {
        title: c.expectedText,
        session: {
          id: 'grouped-1',
          harness: Harness.Codex,
          startTime: '2026-08-12T00:00:00Z',
          durationMins: 2,
          turnCount: 3,
          totalTokens: 500,
          toolCallCount: 0,
          projectHash: ALPHA_HASH,
        },
        matches: [],
      },
      helperGroups: [],
    } as unknown as LocalSessionListItem;
    render(<GroupedItemCell item={item} onRefreshList={() => {}} />);
    return screen.getByText(c.expectedText);
  },

  'all-sessions-row-title': async (c) => {
    render(
      <AllSessions
        sessions={[
          {
            id: 'all-sess-1',
            harness: Harness.ClaudeCode,
            startTime: '2026-08-12T14:20:00.000Z',
            durationMins: 4,
            toolCallCount: 0,
            totalTokens: 1000,
            turnCount: 2,
            project: 'alpha',
            projectHash: ALPHA_HASH,
            preview: c.expectedText,
          },
        ]}
      />,
    );
    return screen.getByText(c.expectedText);
  },

  'home-root-session-title-link': async (c) => {
    function RowHost() {
      return (
        <RootSessionList
          rows={[
            {
              sync: {
                id: 'root-link-1',
                harness: Harness.ClaudeCode,
                hostSlug: '',
                model: '',
                previouslyPushed: false,
                projectName: 'alpha-project',
                projectHash: ALPHA_HASH,
                startTime: '2026-08-12T14:20:00.000Z',
                durationMs: BigInt(60_000),
                totalTokens: 1000,
                turnCount: 2,
                syncStatus: SyncStatus.New,
              },
              publication: { state: LocalPublicationState.Unpublished, autoPublish: false, outsideSelection: false, sessionId: 'root-link-1' },
            },
          ]}
          titles={new Map([['root-link-1', c.expectedText]])}
          previews={new Map([['root-link-1', c.expectedText]])}
          home={{
            rootPage: null,
            previousPage: null,
            children: new Map(),
            expanded: new Set(),
            projects: [],
            projectsLoading: false,
            projectError: null,
            projectFault: null,
            loading: false,
            refreshing: false,
            error: null,
            fault: null,
            total: 1,
            revision: '0',
            loadProjects: vi.fn(async () => {}),
            refresh: vi.fn(async () => {}),
            retry: vi.fn(),
            toggle: vi.fn(),
            more: vi.fn(),
            retryChild: vi.fn(),
          }}
          filter={LocalSyncPublicationFilter.All}
          page={1}
          pageSize={PageSize.P25}
          viewState={{
            groupBy: HomeGroupBy.None,
            visibleColumns: [HomeColumn.Session],
            collapsed: [],
          }}
          total={1}
          onViewStateChange={() => {}}
          onPageChange={() => {}}
          onPageSizeChange={() => {}}
        />
      );
    }
    render(<RowHost />);
    return screen.getByRole('link', { name: c.expectedText });
  },

  'home-root-session-title-static': async (c) => {
    render(
      <RootSessionList
        rows={[
          {
            sync: {
              id: 'root-static-1',
              harness: Harness.ClaudeCode,
              hostSlug: '',
              model: '',
              previouslyPushed: false,
              projectName: 'alpha-project',
              projectHash: ALPHA_HASH,
              startTime: '2026-08-12T14:20:00.000Z',
              durationMs: BigInt(60_000),
              totalTokens: 1000,
              turnCount: 2,
              syncStatus: SyncStatus.New,
            },
            publication: { state: LocalPublicationState.Unpublished, autoPublish: false, outsideSelection: false, sessionId: 'root-static-1' },
          },
        ]}
        titles={new Map([['root-static-1', c.expectedText]])}
        previews={new Map([['root-static-1', c.expectedText]])}
        home={{
          rootPage: null,
          previousPage: null,
          children: new Map(),
          expanded: new Set(),
          projects: [],
          projectsLoading: false,
          projectError: null,
          projectFault: null,
          loading: false,
          refreshing: false,
          error: null,
          fault: null,
          total: 1,
          revision: '0',
          loadProjects: vi.fn(async () => {}),
          refresh: vi.fn(async () => {}),
          retry: vi.fn(),
          toggle: vi.fn(),
          more: vi.fn(),
          retryChild: vi.fn(),
        }}
        filter={LocalSyncPublicationFilter.All}
        page={1}
        pageSize={PageSize.P25}
        viewState={{
          groupBy: HomeGroupBy.None,
          visibleColumns: [HomeColumn.Session],
          collapsed: [],
        }}
        total={1}
        onViewStateChange={() => {}}
        onPageChange={() => {}}
        onPageSizeChange={() => {}}
      />,
    );
    return screen.getByText(c.expectedText);
  },

  'home-root-session-teammate': async (c) => {
    render(
      <RootSessionList
        rows={[
          {
            sync: {
              id: 'root-team-1',
              harness: Harness.ClaudeCode,
              hostSlug: '',
              model: '',
              previouslyPushed: false,
              projectName: 'alpha-project',
              projectHash: ALPHA_HASH,
              startTime: '2026-08-12T14:20:00.000Z',
              durationMs: BigInt(60_000),
              totalTokens: 1000,
              turnCount: 2,
              syncStatus: SyncStatus.New,
              teammate: { name: 'alice', team: 'core-infra', evidence: 'native_dynamic_workflow' },
            },
            publication: { state: LocalPublicationState.Unpublished, autoPublish: false, outsideSelection: false, sessionId: 'root-team-1' },
          },
        ]}
        titles={new Map([['root-team-1', 'Parent session']])}
        previews={new Map([['root-team-1', 'Parent session']])}
        home={{
          rootPage: null,
          previousPage: null,
          children: new Map(),
          expanded: new Set(),
          projects: [],
          projectsLoading: false,
          projectError: null,
          projectFault: null,
          loading: false,
          refreshing: false,
          error: null,
          fault: null,
          total: 1,
          revision: '0',
          loadProjects: vi.fn(async () => {}),
          refresh: vi.fn(async () => {}),
          retry: vi.fn(),
          toggle: vi.fn(),
          more: vi.fn(),
          retryChild: vi.fn(),
        }}
        filter={LocalSyncPublicationFilter.All}
        page={1}
        pageSize={PageSize.P25}
        viewState={{
          groupBy: HomeGroupBy.None,
          visibleColumns: [HomeColumn.Session],
          collapsed: [],
        }}
        total={1}
        onViewStateChange={() => {}}
        onPageChange={() => {}}
        onPageSizeChange={() => {}}
      />,
    );
    return screen.getByText(c.expectedText);
  },

  'home-search-snippet': async (c) => {
    window.history.replaceState({}, '', '/?q=Matched');
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = new URL(String(input), 'http://localhost');
        if (url.pathname === LocalRoute.SearchMessages.pattern) {
          return jsonResponse({
            page: 1,
            perPage: 25,
            total: 1,
            nextItems: [],
            revision: '0',
            ordinarySessionTotal: 1,
            helperThreadTotal: 0,
            items: [
              {
                kind: 'transcript',
                transcript: {
                  session: {
                    id: 'search-sess-1',
                    harness: Harness.ClaudeCode,
                    startTime: '2026-08-12T00:00:00Z',
                    durationMins: 1,
                    turnCount: 2,
                    totalTokens: 100,
                    toolCallCount: 0,
                    project: 'alpha-project',
                    projectHash: ALPHA_HASH,
                  },
                  matches: [
                    {
                      entryIndex: 0,
                      project: 'alpha-project',
                      projectHash: ALPHA_HASH,
                      role: Role.User,
                      score: 1,
                      sessionId: 'search-sess-1',
                      snippet: c.expectedText,
                    },
                  ],
                },
                helperGroups: [],
              },
            ],
          });
        }
        if (url.pathname === LocalRoute.ListPublications.pattern) {
          return jsonResponse({ publications: [] });
        }
        return jsonResponse({
          page: 1,
          perPage: 25,
          total: 0,
          items: [],
          nextItems: [],
          revision: '0',
          projects: [],
        });
      }),
    );
    render(
      <PublishProvider>
        <HomePage />
      </PublishProvider>,
    );
    return screen.findByText((text) => text.includes(c.expectedText));
  },

  'command-palette-search-hit': async (c) => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = new URL(String(input), 'http://localhost');
        if (url.pathname === LocalRoute.SearchMessages.pattern) {
          return jsonResponse({
            page: 1,
            perPage: 25,
            total: 1,
            nextItems: [],
            revision: '0',
            ordinarySessionTotal: 1,
            helperThreadTotal: 0,
            items: [
              {
                kind: 'transcript',
                transcript: {
                  session: {
                    id: 'cmd-sess-1',
                    harness: Harness.Codex,
                    startTime: '2026-08-12T00:00:00Z',
                    durationMins: 1,
                    turnCount: 1,
                    totalTokens: 10,
                    toolCallCount: 0,
                    project: 'alpha-project',
                    projectHash: ALPHA_HASH,
                  },
                  matches: [
                    {
                      entryIndex: 0,
                      project: 'alpha-project',
                      projectHash: ALPHA_HASH,
                      role: Role.User,
                      score: 1,
                      sessionId: 'cmd-sess-1',
                      snippet: c.expectedText,
                    },
                  ],
                },
                helperGroups: [],
              },
            ],
          });
        }
        return jsonResponse({
          items: [
            {
              sessionId: 'cmd-sess-1',
              locationLabel: 'alpha-workspace',
              repositoryLocationId: 'loc-1',
              branch: 'main',
              selectionStatus: 'selected',
            },
          ],
        });
      }),
    );
    render(<CommandPalette />);
    act(() => {
      window.dispatchEvent(new Event(OPEN_COMMAND_PALETTE_EVENT));
    });
    const input = await screen.findByRole('combobox');
    fireEvent.change(input, { target: { value: 'Palette' } });
    return screen.findByText(c.expectedText);
  },

  'map-rail-task-title': async (c) => {
    render(
      <ProjectRail
        projectHash={MAP_PROJECT_HASH}
        projectName="alpha-project"
        sessions={[]}
        coverage={null}
        recentTasks={[makeTask({ title: c.expectedText, sessionId: 'map-sess-1', entryIndex: 1 })]}
        recentTasksError={null}
        nowMs={Date.now()}
      />,
    );
    return screen.getByText(c.expectedText);
  },

  'map-rail-all-conversations': async (c) => {
    render(
      <ProjectRail
        projectHash={MAP_PROJECT_HASH}
        projectName="alpha-project"
        sessions={[makeMapSession({ id: 'map-conv-1', preview: c.expectedText })]}
        coverage={null}
        recentTasks={[]}
        recentTasksError={null}
        nowMs={Date.now()}
      />,
    );
    return screen.getByText(c.expectedText);
  },

  'map-rail-task-labels': async (c) => {
    render(
      <NodeRail
        projectHash={MAP_PROJECT_HASH}
        projectName="alpha-project"
        nodeId="internal/ingest"
        detail={{
          ...NODE_DETAIL,
          shapedBy: [makeTask({ title: 'Map node task', labels: [c.expectedText], sessionId: 'map-sess-2' })],
          recentCommits: [],
        }}
        error={null}
        sessions={[]}
        coupling={[]}
        onSelectNode={() => {}}
        onClose={() => {}}
        nowMs={Date.now()}
      />,
    );
    return screen.getByText(c.expectedText);
  },

  'map-rail-commit-subject': async (c) => {
    render(
      <NodeRail
        projectHash={MAP_PROJECT_HASH}
        projectName="alpha-project"
        nodeId="internal/ingest"
        detail={{
          ...NODE_DETAIL,
          shapedBy: [],
          recentCommits: [makeCommitRef('abc1234', c.expectedText, Date.now(), [])],
        }}
        error={null}
        sessions={[]}
        coupling={[]}
        onSelectNode={() => {}}
        onClose={() => {}}
        nowMs={Date.now()}
      />,
    );
    return screen.getByText(c.expectedText);
  },

  'map-rail-commit-session-preview': async (c) => {
    render(
      <NodeRail
        projectHash={MAP_PROJECT_HASH}
        projectName="alpha-project"
        nodeId="internal/ingest"
        detail={{
          ...NODE_DETAIL,
          shapedBy: [],
          recentCommits: [makeCommitRef('abc1234', 'commit msg', Date.now(), ['commit-sess-1'])],
        }}
        error={null}
        sessions={[makeMapSession({ id: 'commit-sess-1', preview: c.expectedText })]}
        coupling={[]}
        onSelectNode={() => {}}
        onClose={() => {}}
        nowMs={Date.now()}
      />,
    );
    return screen.getByText(c.expectedText);
  },

  'review-surface-changes': async (c) => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        jsonResponse({
          repoFound: true,
          defaultBranch: 'main',
          changes: [],
          recentCommits: [
            {
              hash: 'c1d4a3',
              subject: 'squarify treemap',
              timeMs: Date.UTC(2026, 5, 27, 10, 0, 0),
              hasSession: true,
              sessionIds: ['rev-sess-1'],
              associations: [],
            },
          ],
          rewrittenCommits: [],
          sessions: [
            {
              sessionId: 'rev-sess-1',
              harness: Harness.ClaudeCode,
              hasCommitBinding: false,
              title: c.expectedText,
            },
          ],
        }),
      ),
    );
    render(<ReviewSurface projectHash={ALPHA_HASH} branch={null} />);
    const hits = await screen.findAllByText(c.expectedText);
    return hits[0];
  },

  'review-surface-change-detail': async (c) => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = new URL(String(input), 'http://localhost');
        if (url.pathname.endsWith('/change')) {
          return jsonResponse({
            branch: 'feat/x',
            baseRef: 'abc',
            defaultBranch: 'main',
            files: [{ path: c.expectedText, status: 'M', linesAdded: 1, linesRemoved: 0 }],
            slice: { nodes: [], structureEdges: [], activityEdges: [] },
            newEdges: [],
            removedEdges: [],
            newNodes: [],
            removedNodes: [],
            violations: [],
            work: [
              {
                sessionId: 'det-sess-1',
                title: 'Review detail session work title',
                harness: Harness.ClaudeCode,
                binding: ChangeBinding.Bound,
                tasks: [],
              },
            ],
            unrecordedCommits: [],
            unusual: [],
            frictions: [],
            linesAdded: 1,
            linesRemoved: 0,
            outputTokens: 100,
            costUsd: null,
          });
        }
        return jsonResponse({
          repoFound: true,
          defaultBranch: 'main',
          changes: [
            {
              branch: 'feat/x',
              merged: false,
              baseHash: 'abc',
              tipCommitMs: Date.UTC(2026, 5, 27, 10, 0, 0),
              sessionCount: 1,
              aheadCount: 1,
              behindCount: 0,
              filesChanged: 1,
              taskCount: 1,
              newEdges: 0,
              removedEdges: 0,
              violations: 0,
            },
          ],
          recentCommits: [],
          rewrittenCommits: [],
          sessions: [],
        });
      }),
    );
    render(<ReviewSurface projectHash={ALPHA_HASH} branch="feat/x" />);
    return screen.findByText(c.expectedText);
  },

  'session-detail-transcript-viewer': async (c) => {
    envState.wsChannel = (sub) => {
      const topic = (sub as { topic?: string })?.topic;
      return topic === ChannelTopic.SessionDetail ? strikeMountedWebFixture.sessionDetail : { sessions: null };
    };
    const routeQuery = parseTranscriptRouteQuery(new URLSearchParams())!;
    render(
      <PublishProvider>
        <SessionDetailV2
          sessionId={strikeMountedWebFixture.sessionDetail.id}
          projectHash={strikeMountedWebFixture.projectHash}
          projectName={strikeMountedWebFixture.projectName}
          routeQuery={routeQuery}
        />
      </PublishProvider>,
    );
    return screen.findByText((text) => text.includes(c.expectedText));
  },

  'session-detail-trajectory-graph': async (c) => {
    const user = userEvent.setup();
    envState.wsChannel = (sub) => {
      const topic = (sub as { topic?: string })?.topic;
      return topic === ChannelTopic.SessionDetail ? strikeMountedWebFixture.sessionDetail : { sessions: null };
    };
    const routeQuery = parseTranscriptRouteQuery(new URLSearchParams())!;
    const view = render(
      <PublishProvider>
        <SessionDetailV2
          sessionId={strikeMountedWebFixture.sessionDetail.id}
          projectHash={strikeMountedWebFixture.projectHash}
          projectName={strikeMountedWebFixture.projectName}
          routeQuery={routeQuery}
        />
      </PublishProvider>,
    );
    const graphToggle = await waitFor(() => {
      const toggle = view.container.querySelectorAll('.txn-viewtoggle button')[1];
      if (!toggle) throw new Error('graph toggle not rendered');
      return toggle;
    });
    await user.click(graphToggle);
    const graphNodeText = await waitFor(() => {
      const graphRoot = view.container.querySelector('.tb-graph');
      if (!graphRoot) throw new Error('graph view did not mount');
      const hit = [...graphRoot.querySelectorAll('*')].find((node) => node.textContent?.includes(c.expectedText));
      if (!hit) throw new Error('graph node text not rendered');
      return hit;
    });
    return graphNodeText;
  },

  'session-detail-scope-chip': async (c) => {
    envState.wsChannel = (sub) => {
      const topic = (sub as { topic?: string })?.topic;
      return topic === ChannelTopic.SessionDetail ? strikeMountedWebFixture.sessionDetail : { sessions: null };
    };
    const params = new URLSearchParams({ scope: 'file', scopeVal: 'src/auth/secret.ts' });
    envState.searchParams = params;
    const routeQuery = parseTranscriptRouteQuery(params)!;
    render(
      <PublishProvider>
        <SessionDetailV2
          sessionId={strikeMountedWebFixture.sessionDetail.id}
          projectHash={strikeMountedWebFixture.projectHash}
          projectName={strikeMountedWebFixture.projectName}
          routeQuery={routeQuery}
        />
      </PublishProvider>,
    );
    return screen.findByText(c.expectedText);
  },

  'session-detail-detected-prs': async (c) => {
    const prs: SessionPullRequest[] = [
      {
        owner: 'storytold',
        repo: 'photocraft',
        number: 42,
        url: 'https://github.com/storytold/photocraft/pull/42',
        source: 'gh_pr_create',
      },
    ];
    render(<DetectedPullRequests pullRequests={prs} />);
    return screen.getByText((text) => text.includes(c.expectedText));
  },

  'review-change-graph-dormant': async (c) => {
    render(
      <ChangeGraph
        projectHash={ALPHA_HASH}
        projectName="alpha-project"
        payload={{
          ...REVIEW_LIST_PAYLOAD,
          recentCommits: [
            {
              hash: 'deadbeef',
              subject: c.expectedText,
              timeMs: Date.now() - 3_600_000,
              hasSession: true,
              sessionIds: ['s1'],
              associations: [],
            },
          ],
        }}
      />,
    );
    return screen.getByText(c.expectedText);
  },

  'review-diff-view-dormant': async (c) => {
    render(
      <ReviewDiffView
        hunks={[
          {
            header: '@@ -1,1 +1,1 @@',
            oldStart: 1,
            oldLines: 1,
            newStart: 1,
            newLines: 1,
            lines: [{ kind: DiffLineKind.Add, text: c.expectedText }],
          },
        ]}
      />,
    );
    return screen.getByText(c.expectedText);
  },

  'review-change-detail-dormant': async (c) => {
    render(
      <LegacyChangeDetail
        projectHash={ALPHA_HASH}
        projectName="alpha-project"
        branch="feat/x"
        payload={{
          ...CHANGE_DETAIL_PAYLOAD,
          work: [
            {
              sessionId: 'dormant-sess-1',
              title: c.expectedText,
              harness: Harness.ClaudeCode,
              binding: ChangeBinding.Bound,
              tasks: [],
            },
          ],
        }}
      />,
    );
    return screen.getByText(c.expectedText);
  },

  'dev-visual-harness': async (c) => {
    render(<VisualHarnessPage />);
    const matches = await screen.findAllByText((text) => text.includes(c.expectedText));
    return matches[matches.length - 1];
  },

  'dev-changes-harness': async (c) => {
    render(<ChangesHarnessPage />);
    return screen.findByText(c.expectedText);
  },
};

describe('feedback mask mount points', () => {
  beforeEach(() => {
    envState.searchParams = new URLSearchParams();
    envState.pathname = `/projects/${ALPHA_HASH}/sess-1`;
    envState.wsChannel = () => ({ sessions: [] });
    envState.previewListener = null;
    envState.previewLines = [];
    window.localStorage.clear();
    if (typeof HTMLElement.prototype.scrollIntoView !== 'function') {
      Object.defineProperty(HTMLElement.prototype, 'scrollIntoView', {
        configurable: true,
        value: () => undefined,
      });
    }
    vi.stubGlobal(
      'ResizeObserver',
      class ResizeObserver {
        observe() {}
        unobserve() {}
        disconnect() {}
      },
    );
  });

  afterEach(() => {
    cleanup();
    document.body.innerHTML = '';
    window.history.replaceState({}, '', '/');
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it('covers every non-test file using feedbackMaskProps in the mount-point fixture', () => {
    const srcRoot = resolve(process.cwd(), 'src');
    const filesUsingHelper = collectSourceFiles(srcRoot)
      .filter((fullPath) => {
        const rel = relative(process.cwd(), fullPath).replaceAll('\\', '/');
        if (rel === 'src/lib/feedback/masking.ts') return false;
        return readFileSync(fullPath, 'utf8').includes('feedbackMaskProps(');
      })
      .map((fullPath) => `src/${relative(srcRoot, fullPath).replaceAll('\\', '/')}`)
      .sort();

    const declaredFiles = new Set(MOUNT_POINTS.map((c) => c.file));
    for (const file of filesUsingHelper) {
      expect(declaredFiles.has(file), `${file} uses feedbackMaskProps without a mount-point case`).toBe(true);
    }

    const rendererNames = new Set(Object.keys(RENDERERS));
    for (const c of MOUNT_POINTS) {
      expect(rendererNames.has(c.name), `missing renderer for ${c.name}`).toBe(true);
    }
  });

  it.each(MOUNT_POINTS)('$name ($file)', async (c) => {
    const el = await RENDERERS[c.name](c);
    assertMaskedWithCategory(el, c.category);
  });

  it('keeps RedactionReview (.rdx-code) on /share masked in MaskMode.Unmasked', async () => {
    const redactionCase = MOUNT_POINTS.find((c) => c.name === 'share-redaction-review')!;
    const el = await RENDERERS['share-redaction-review'](redactionCase);
    const codeBlock = el.closest('.rdx-code') ?? el;
    expect(isInsideMaskedElement(codeBlock, MaskMode.Masked)).toBe(true);
    expect(isInsideMaskedElement(codeBlock, MaskMode.Unmasked)).toBe(true);
  });
});
