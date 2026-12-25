import { readdirSync, readFileSync } from 'node:fs';
import { basename, dirname, relative, resolve } from 'node:path';
import { useState } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { parse } from 'yaml';
import {
  AutoPublishEvent,
  AutoPublishHookStatus,
  AutoPublishRuleKind,
  ChangeBinding,
  ChannelTopic,
  DiffLineKind,
  Harness,
  LocalKickstartPreviewContinuation,
  LocalArtifactIdentityKind,
  LocalPublicationState,
  LocalSettingKind,
  LocalSyncPublicationFilter,
  PageSize,
  RedactionCategoryLabel,
  Role,
  SyncStatus,
  type AutoPublishRule,
  type LocalSetting,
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
import { SelectionNodeKind, SettingRow } from '@/lib/ft-ui';
import { kickstartCopy } from '@/lib/kickstart/copy';
import type { KickstartSession } from '@/lib/kickstart/model';
import {
  KickstartConnectAnswer,
  KickstartDiffLineType,
  KickstartFieldKind,
  KickstartIngestState,
  KickstartLineKind,
  KickstartScanState,
  KickstartScope,
  KickstartStopKind,
} from '@/lib/kickstart/values';
import { parseTranscriptRouteQuery, type ProjectHash } from '@/lib/navigation/projectRoutes';
import { PublishProvider } from '@/contexts/PublishContext';
import { FaultOperation, WebFault } from '@/lib/faults';
import { DEFAULT_REDACTION_LEVEL } from '@/lib/share/redactions';
import { buildFrame } from '@/test/fixtures/sourcePreviewStream';
import { displayProject } from '@/lib/quality/utils';
import { REDACTION_STEP_MATCH, REDACTION_STEP_SESSION } from '@/test/fixtures/redaction-step';
import { loadSettingsResponse } from '@/test/fixtures/settings';
import { strikeMountedWebFixture } from '@/test/fixtures/strikeMountedWeb';
import { GRAPH, makeCommitRef, makeSession as makeMapSession, makeTask, NODE_DETAIL, PROJECT_HASH as MAP_PROJECT_HASH, REVIEW, TASKS } from '@/app/map/lib/test-fixtures';
import { CHANGE_DETAIL_PAYLOAD, REVIEW_LIST_PAYLOAD } from '@/app/review/[[...segments]]/test-fixtures';
import type { SessionPullRequest } from '@/lib/api/session-extras';
import type { LocalSessionListItem } from '@/lib/api/grouped';

// -- External environment / transport mocks (never mock subjects under test) --

const envState = vi.hoisted(() => ({
  searchParams: new URLSearchParams(),
  pathname: `/projects/${'a'.repeat(64)}/sess-1`,
  wsChannel: (_sub: unknown): unknown => ({ sessions: [] }),
  channelFault: null as WebFault | null,
  connectionFault: null as WebFault | null,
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
    channelFault: envState.channelFault,
    connectionFault: null,
    refresh: vi.fn(),
  }),
  useConnectionState: () => ({ connected: true, connectionFault: envState.connectionFault }),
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
import { ImportPrivacyStep } from '@/components/setup/ImportPrivacyStep';
import { FirstSessionsList } from '@/components/setup/FirstSessionsList';
import { Importing } from '@/components/setup/Importing';
import { ReviewSaveStep } from '@/components/setup/ReviewSaveStep';
import { SelectionStep } from '@/components/kickstart/SelectionStep';
import SessionPreview from '@/components/kickstart/SessionPreview';
import { FinishPanel } from '@/components/kickstart/FinishPanel';
import { ConfigDiff } from '@/components/kickstart/ConfigDiff';
import { RedactionDiffView } from '@/components/session-detail/RedactionDiffView';
import { RedactionStep } from '@/components/share/RedactionStep';
import { SessionPicker } from '@/components/share/SessionPicker';
import { PushStep } from '@/components/share/PushStep';
import { PublishJobsDock } from '@/components/share/PublishJobsDock';
import { PublishJobsProvider } from '@/contexts/PublishJobsContext';
import * as publishing from '@/lib/share/publishing';
import { HelperGroupTree } from '@/components/share/HelperGroupTree';
import { INITIAL_LIST_GENERATION, nextListGeneration } from '@/lib/sessions/listGeneration';
import { GroupedItemCell } from '@/components/sessions/GroupedSessionRows';
import { GroupedSessionsSection } from '@/components/sessions/GroupedSessionsSection';
import { AllSessions } from '@/components/sessions/AllSessions';
import { RootSessionList } from '@/components/home/RootSessionList';
import { HomeColumn, HomeGroupBy } from '@/components/home/homeColumns';
import LegacyHomeBrowse from '@/components/home/LegacyHomeBrowse';
import HomePage from '@/app/page';
import { CommandPalette, OPEN_COMMAND_PALETTE_EVENT } from '@/components/command/CommandPalette';
import { Breadcrumbs } from '@/components/Breadcrumbs';
import { NodeRail, ProjectRail } from '@/app/map/[[...segments]]/MapRail';
import { ReviewSurface } from '@/app/review/[[...segments]]/ReviewSurface';
import { SessionDetailV2 } from '@/components/session-detail/v2/SessionDetailV2';
import { DetectedPullRequests } from '@/components/session-detail/v2/panels/DetectedPullRequests';
import { ChangeGraph } from '@/app/review/[[...segments]]/ChangeGraph';
import { DiffView as ReviewDiffView } from '@/app/review/[[...segments]]/DiffView';
import { ChangeDetail as LegacyChangeDetail } from '@/app/review/[[...segments]]/ChangeDetail';
import VisualHarnessPage from '@/app/dev/visual-harness/page';
import ChangesHarnessPage from '@/app/dev/changes-harness/page';
import { MapPageClient, MapShell } from '@/app/map/[[...segments]]/MapPageClient';
import { ProjectPicker } from '@/components/picker/ProjectPicker';
import { TimeStrip } from '@/components/map/TimeStrip';
import { AnalyticsPageClient } from '@/app/analytics/AnalyticsPageClient';
import { ChangeTreemap } from '@/app/review/[[...segments]]/ChangeTreemap';
import { ShareWizardClient } from '@/app/share/ShareWizardClient';
import { freshVillageAuthReader } from '@/test/freshVillageAuth';
import VillagePageClient from '@/app/village/VillagePageClient';
import SettingsPageClient from '@/app/settings/SettingsPageClient';
import { SettingKeyRow } from '@/components/settings/SettingKeyRow';
import { VillageAccountRow } from '@/components/settings/VillageAccountRow';
import { CustomPatterns } from '@/components/settings/CustomPatterns';
import { AutoPublishRules } from '@/components/settings/AutoPublishRules';
import { ServerText } from '@/components/ServerText';
import { ConnectionFaultNotice } from '@/components/ConnectionFaultNotice';
import { LocalOwnershipRow } from '@/components/settings/LocalOwnershipRow';
import { ConflictPane } from '@/components/kickstart/ConflictPane';
import { useTranscriptPublish } from '@/components/session-detail/v2/publish/useTranscriptPublish';

// -- Fixture loading -----------------------------------------------------------

const FIXTURE_PATH = 'src/components/feedback/testdata/mask_mount_points.yaml';
const OBSERVATIONS_PATH = 'src/lib/village/testdata/observations.yaml';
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

/** A file that draws words of the server through ServerText or FaultText, and what each one is. */
interface ServerTextFile {
  readonly file: string;
  readonly texts: readonly string[];
}

/** A file that draws an error text without ServerText, how often, and why that is safe. */
interface BareErrorTextFile {
  readonly file: string;
  readonly count: number;
  readonly why: string;
}

function requireUniqueStringList(value: unknown, label: string): readonly string[] {
  if (
    !Array.isArray(value) ||
    value.length === 0 ||
    value.some((n) => typeof n !== 'string' || n.length === 0) ||
    new Set(value).size !== value.length
  ) {
    throw new Error(`${label} must be unique non-empty strings`);
  }
  return value as string[];
}

function loadMountPointFixture(): {
  cases: MountPointCase[];
  dedicatedRequiredNames: readonly string[];
  serverTexts: readonly ServerTextFile[];
  bareErrorTexts: readonly BareErrorTextFile[];
} {
  const root = requireRecord(
    parseStrictYAML(readFileSync(resolve(process.cwd(), FIXTURE_PATH), 'utf8'), 'mask_mount_points'),
    'mask_mount_points',
  );
  requireExactRequiredFields(root, ['dedicatedRequiredNames', 'requiredNames', 'cases', 'serverTexts', 'bareErrorTexts'], 'mask_mount_points');
  const dedicatedRequiredNames = requireUniqueStringList(root.dedicatedRequiredNames, 'mask_mount_points.dedicatedRequiredNames');
  const requiredNames = requireUniqueStringList(root.requiredNames, 'mask_mount_points.requiredNames');
  if (!Array.isArray(root.cases) || root.cases.length === 0) {
    throw new Error('mask_mount_points.cases must be a non-empty array');
  }
  const rows = root.cases.map((row, index) => requireRecord(row, `mask_mount_points.cases[${index}]`));
  requireUniqueNames(rows, 'mask_mount_points.cases');

  const names = rows.map((row) => row.name as string);
  const missing = requiredNames.filter((name) => !names.includes(name));
  const undeclared = names.filter((name) => !requiredNames.includes(name));
  if (missing.length > 0 || undeclared.length > 0) {
    throw new Error(
      `mask_mount_points cases mismatch requiredNames (missing: ${missing.join(', ') || 'none'}; undeclared: ${undeclared.join(', ') || 'none'})`,
    );
  }

  const cases = rows.map((row, index) => {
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

  const serverTexts = (root.serverTexts as unknown[]).map((value, index) => {
    const label = `mask_mount_points.serverTexts[${index}]`;
    const row = requireRecord(value, label);
    requireExactRequiredFields(row, ['file', 'texts'], label);
    return { file: String(row.file), texts: requireUniqueStringList(row.texts, `${label}.texts`) };
  });
  const bareErrorTexts = (root.bareErrorTexts as unknown[]).map((value, index) => {
    const label = `mask_mount_points.bareErrorTexts[${index}]`;
    const row = requireRecord(value, label);
    requireExactRequiredFields(row, ['file', 'count', 'why'], label);
    return { file: String(row.file), count: Number(row.count), why: String(row.why) };
  });
  return { cases, dedicatedRequiredNames, serverTexts, bareErrorTexts };
}

const {
  cases: MOUNT_POINTS,
  dedicatedRequiredNames: DEDICATED_REQUIRED_NAMES,
  serverTexts: SERVER_TEXTS,
  bareErrorTexts: BARE_ERROR_TEXTS,
} = loadMountPointFixture();
const SERVER_SECRET = 'failed reading /home/alice/secret-project';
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

function renderPicker(label: string): void {
  render(
    <FirstSessionsList
      nodes={[{ id: 's-one', kind: 'session', state: 'none', label }]}
      chosen={[]}
      onSelectionChange={vi.fn()}
      sessionId="ses-selection"
      scanGeneration={0}
    />,
  );
}

const SETUP_SESSION: KickstartSession = {
  id: 'ks-1',
  scope: KickstartScope.Full,
  revision: 1,
  openedAt: '2026-08-12T00:00:00Z',
  stops: [],
  connect: { offered: false, afterStop: null, prompt: null, skip: null },
  scan: { state: KickstartScanState.Done, phase: null, notice: null, done: 0, total: 0, error: null, lockedNodes: 0, droppedSelections: 0, droppedLabels: [] },
  village: { connected: false, url: null, userId: null },
  conflicts: [],
};

/** Mounts the online page with one saved collective of this name. */
async function renderVillage(collective: string): Promise<HTMLElement> {
  const { catalog } = parse(readFileSync(resolve(process.cwd(), OBSERVATIONS_PATH), 'utf8'), { merge: true }) as {
    catalog: { collectives: { name: string }[] };
  };
  catalog.collectives[0].name = collective;
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), 'http://localhost');
      if (url.pathname === LocalRoute.GetSyncAuth.pattern) return jsonResponse({ authenticated: true });
      return jsonResponse(catalog);
    }),
  );
  freshVillageAuthReader();
  const { container } = render(<VillagePageClient />);
  await screen.findAllByText(collective);
  return container;
}

type MountRenderer = (c: MountPointCase) => Promise<Element>;

const RENDERERS: Record<string, MountRenderer> = {
  'setup-review-username': async (c) => {
    const stop = { key: 'how', kind: KickstartStopKind.Config, title: 'how', visible: true, intro: null, hints: [], summary: null, diff: null };
    const { container } = render(
      <ReviewSaveStep
        stop={{ ...stop, key: 'review', kind: KickstartStopKind.Review, fields: [] }}
        session={{
          ...SETUP_SESSION,
          stops: [
            {
              ...stop,
              fields: [{ key: 'connect', kind: KickstartFieldKind.Action, label: 'publishing', description: null, value: null, options: [], example: [], refusal: null }],
            },
          ],
        }}
        api={{ refusal: [], resolve: vi.fn() } as unknown as Parameters<typeof ReviewSaveStep>[0]['api']}
        copy={kickstartCopy(KickstartScope.Full)}
        how={KickstartConnectAnswer.Accept}
        username={c.expectedText}
        onEdit={vi.fn()}
      />,
    );
    expect(isInsideMaskedElement(container.querySelector('dt')!, MaskMode.Masked)).toBe(false);
    return screen.getByText(c.expectedText);
  },

  'server-text': async (c) => {
    render(<ServerText>{c.expectedText}</ServerText>);
    return screen.getByText(c.expectedText);
  },

  'review-treemap-dormant': async (c) => {
    const { container } = render(
      <ChangeTreemap
        payload={{ ...CHANGE_DETAIL_PAYLOAD, files: [{ ...CHANGE_DETAIL_PAYLOAD.files[0], path: c.expectedText }] }}
        onSelectFile={vi.fn()}
      />,
    );
    expect(isInsideMaskedElement(container.querySelector('.v2-eyebrow')!, MaskMode.Masked)).toBe(false);
    return screen.getByRole('button', { name: (name) => name.includes(c.expectedText) });
  },

  'settings-load-error': async (c) => {
    vi.stubGlobal('fetch', vi.fn(async () => jsonResponse({ error: c.expectedText }, 500)));
    render(<SettingsPageClient section="advanced" />);
    return screen.findByText((text) => text.includes(c.expectedText));
  },

  'share-load-error': async (c) => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) =>
        String(input).includes('/config/mock') ? jsonResponse({ enabled: false }) : jsonResponse({ error: c.expectedText }, 500)),
    );
    const { container } = render(<PublishProvider><ShareWizardClient /></PublishProvider>);
    const details = await screen.findByText((text) => text.includes(c.expectedText));
    expect(isInsideMaskedElement(container.querySelector('summary')!, MaskMode.Masked)).toBe(false);
    return details;
  },

  'village-observations': async (c) => {
    const container = await renderVillage(c.expectedText);
    expect(isInsideMaskedElement(container.querySelector('h1')!, MaskMode.Masked)).toBe(false);
    return screen.getAllByText(c.expectedText)[0];
  },

  'village-history-collective-filter': async (c) => {
    const user = userEvent.setup();
    const container = await renderVillage('any collective');
    const [, history] = screen.getAllByRole('tab');
    await user.click(history);
    const input = await waitFor(() => {
      const field = container.querySelector('#history-collective');
      expect(field).not.toBeNull();
      return field!;
    });
    await user.type(input, c.expectedText);
    expect(input).toHaveValue(c.expectedText);
    return input;
  },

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
          followImport: vi.fn(),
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
          followImport: vi.fn(),
          importNow: vi.fn(async () => {}),
          reopen: vi.fn(async () => {}),
          dismissOverwritten: vi.fn(),
        }}
      />,
    );
    return screen.getByText((text) => text.includes(c.expectedText));
  },

  'kickstart-selection-dropped-labels': async (c) => {
    const { container } = render(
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
          scan: {
            state: KickstartScanState.Done,
            phase: null,
            notice: null,
            done: 1,
            total: 1,
            error: null,
            lockedNodes: 0,
            droppedSelections: 1,
            droppedLabels: [c.expectedText],
          },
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
          followImport: vi.fn(),
          importNow: vi.fn(async () => {}),
          reopen: vi.fn(async () => {}),
          dismissOverwritten: vi.fn(),
        }}
      />,
    );
    const status = container.querySelector('[role="status"]')!;
    expect(status).not.toBeNull();
    expect(isInsideMaskedElement(status, MaskMode.Masked)).toBe(false);
    return screen.getByText(c.expectedText);
  },

  'setup-redaction-example': async (c) => {
    render(
      <ImportPrivacyStep
        stop={{
          key: 'import-privacy',
          kind: KickstartStopKind.Config,
          title: 'import & privacy',
          visible: true,
          intro: null,
          hints: [],
          fields: [{
            key: 'redaction-level',
            kind: KickstartFieldKind.Choice,
            label: 'redaction',
            description: null,
            value: 'standard',
            options: [{ value: 'standard', label: 'standard', description: null }],
            example: [
              { kind: KickstartLineKind.Before, text: c.expectedText },
              { kind: KickstartLineKind.After, text: '<EMAIL>' },
            ],
            refusal: null,
          }],
          summary: null,
          diff: null,
        }}
        answer={vi.fn()}
      />,
    );
    return screen.getByText(c.expectedText);
  },

  'setup-session-search': async (c) => {
    renderPicker('any session');
    return screen.getByRole('searchbox', { name: c.expectedText });
  },

  'setup-import-projects': async (c) => {
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({
      status: 'running',
      progress: { 'EXTRACT+WRITE': { total: 2, done: 1 } },
      projects: [{ label: c.expectedText, total: 2, done: 1 }],
    })));
    render(
      <Importing
        rail={{ steps: [], current: null, completed: new Set(), reachable: new Set(), onJump: vi.fn() }}
        ingest={{ state: KickstartIngestState.Running, note: null, error: null, new: 0, updated: 0 }}
        notes={[]}
        error={null}
        importAgain={vi.fn()}
        onStatus={vi.fn()}
        onExit={vi.fn()}
        onFinish={vi.fn()}
      />,
    );
    return screen.findByText(c.expectedText);
  },

  'setup-session-tree': async (c) => {
    renderPicker(c.expectedText);
    return screen.getByText(c.expectedText);
  },

  'setup-session-preview': async (c) => {
    const label = 'any session';
    renderPicker(label);
    fireEvent.click(screen.getByRole('button', { name: `preview ${label}` }));
    return screen.getByRole('button', { name: c.expectedText });
  },

  'kickstart-finish-config-path': async (c) => {
    const idleIngest = {
      state: KickstartIngestState.Idle,
      new: 0,
      updated: 0,
      note: null,
      error: null,
    };
    const { container } = render(
      <FinishPanel
        copy={kickstartCopy(KickstartScope.Full)}
        committed={{
          configPath: c.expectedText,
          diagnostics: [],
          nextSteps: [],
          ingest: idleIngest,
        }}
        ingest={idleIngest}
        importNow={() => {}}
        error={null}
      />,
    );
    expect(isInsideMaskedElement(container.querySelector('.ks-intro')!, MaskMode.Masked)).toBe(false);
    return screen.getByText(c.expectedText);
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

  'share-session-picker-location': async (c) => {
    const { container } = render(
      <SessionPicker
        sessions={[
          {
            id: 'share-sess-loc-1',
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
            preview: 'Session preview',
            locationLabel: c.expectedText,
            repositoryLocationId: 'loc-1',
            branch: '',
          },
          {
            id: 'share-sess-loc-1-elsewhere',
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
            preview: 'Session preview',
            locationLabel: 'elsewhere',
            repositoryLocationId: 'loc-2',
            branch: '',
          },
        ]}
        selectedIds={new Set()}
        onSelectionChange={() => {}}
        onNext={() => {}}
        onFooterActionsChange={() => {}}
      />,
    );
    const locationHeading = container.querySelector('h3');
    expect(locationHeading).not.toBeNull();
    expect(isInsideMaskedElement(locationHeading!, MaskMode.Masked)).toBe(false);
    expect(isInsideMaskedElement(container.querySelector('h4')!, MaskMode.Masked)).toBe(false);
    return screen.getByText(c.expectedText);
  },

  'share-session-picker-project': async (c) => {
    const { container } = render(
      <SessionPicker
        sessions={[
          {
            id: 'share-sess-proj-1',
            provider: Harness.ClaudeCode,
            projectName: c.expectedText,
            projectHash: ALPHA_HASH,
            hostSlug: 'local',
            startTime: '2026-08-12T00:00:00Z',
            durationMins: 5,
            totalTokens: 1200,
            conversationTurns: 3,
            model: 'claude',
            shareStatus: 'new',
            preview: 'Session preview',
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
    const projectHeading = container.querySelector('h2')!;
    expect(projectHeading).not.toBeNull();
    expect(isInsideMaskedElement(projectHeading.querySelector('input[type="checkbox"]')!, MaskMode.Masked)).toBe(false);
    return screen.getByText(c.expectedText);
  },

  'share-session-picker-branch': async (c) => {
    const { container } = render(
      <SessionPicker
        sessions={[
          {
            id: 'share-sess-br-1',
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
            preview: 'Session preview',
            locationLabel: 'workspace',
            repositoryLocationId: 'loc-1',
            branch: c.expectedText,
          },
          {
            id: 'share-sess-br-1-elsewhere',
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
            preview: 'Session preview',
            locationLabel: 'elsewhere',
            repositoryLocationId: 'loc-2',
            branch: '',
          },
        ]}
        selectedIds={new Set()}
        onSelectionChange={() => {}}
        onNext={() => {}}
        onFooterActionsChange={() => {}}
      />,
    );
    const branchHeading = container.querySelector('h4')!;
    expect(branchHeading).not.toBeNull();
    expect(isInsideMaskedElement(branchHeading, MaskMode.Masked)).toBe(false);
    return screen.getByText(c.expectedText);
  },

  'share-push-step-title': async (c) => {
    render(
      <PushStep
        sessions={[{
          id: 'push-sess-1',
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
        }]}
        selectedIds={new Set(['push-sess-1'])}
        onFooterActionsChange={() => {}}
      />,
    );
    return screen.getByText(c.expectedText);
  },

  'share-push-step-collective': async (c) => {
    vi.spyOn(publishing, 'fetchVillageCollectives').mockResolvedValueOnce([{
      group: { id: '33333333-3333-4333-8333-333333333333', name: c.expectedText, member_count: 2, acceptance_mode: 'open' },
    } as unknown as Awaited<ReturnType<typeof publishing.fetchVillageCollectives>>[number]]);
    render(
      <PushStep
        sessions={[{
          id: 'push-sess-1',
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
          preview: 'Session preview',
        }]}
        selectedIds={new Set(['push-sess-1'])}
        onFooterActionsChange={() => {}}
      />,
    );
    return screen.findByText(c.expectedText);
  },

  'share-publish-jobs-dock': async (c) => {
    const session = { id: 'sess-1', harness: 'claude-code', startTime: '2026-02-24T09:00:00Z', durationMins: 1, totalTokens: 1, turnCount: 1, toolCallCount: 0, preview: c.expectedText };
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => Response.json(String(input).includes(LocalRoute.ListSyncJobs.path())
      ? { jobs: [{ sessionId: session.id, step: 'preparing' }] }
      : String(input).includes(LocalRoute.ListPublications.path()) ? { publications: [] } : { sessions: [session] }));
    render(<PublishJobsProvider><PublishJobsDock /></PublishJobsProvider>);
    await userEvent.setup().click(await screen.findByRole('button', { expanded: false }));
    return screen.findByText(c.expectedText);
  },

  'share-helper-group-tree': async (c) => {
    const user = userEvent.setup();
    const view = render(
      <HelperGroupTree
        groups={[{ groupId: 'hg-1', helperThreadCount: 1, memberScope: 'scope-1' }]}
        listGeneration={nextListGeneration(INITIAL_LIST_GENERATION)}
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
    render(<GroupedItemCell item={item} listGeneration={nextListGeneration(INITIAL_LIST_GENERATION)} onRefreshList={() => {}} />);
    return screen.getByText(c.expectedText);
  },

  'grouped-sessions-project-cell': async (c) => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        jsonResponse({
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
                title: 'Grouped project session',
                session: {
                  id: 'grouped-proj-1',
                  harness: Harness.Codex,
                  startTime: '2026-08-12T00:00:00Z',
                  durationMins: 2,
                  turnCount: 3,
                  totalTokens: 500,
                  toolCallCount: 0,
                  project: `/Users/alice/work/${c.expectedText}`,
                  projectHash: ALPHA_HASH,
                },
                matches: [],
              },
              helperGroups: [],
            },
          ],
        }),
      ),
    );
    const { container } = render(<GroupedSessionsSection variant="sessions" heading="grouped sessions" />);
    const cell = await waitFor(() => {
      const el = container.querySelector('td .home-project');
      if (!el) throw new Error('grouped project cell not rendered');
      return el;
    });
    expect(cell.textContent).toBe(c.expectedText);
    expect(isInsideMaskedElement(container.querySelector('h2')!, MaskMode.Masked)).toBe(false);
    return cell;
  },

  'grouped-sessions-group-header': async (c) => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        jsonResponse({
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
                title: 'Grouped header session',
                session: {
                  id: 'grouped-hdr-1',
                  harness: Harness.Codex,
                  startTime: '2026-08-12T00:00:00Z',
                  durationMins: 2,
                  turnCount: 3,
                  totalTokens: 500,
                  toolCallCount: 0,
                  project: `/Users/alice/work/${c.expectedText}`,
                  projectHash: ALPHA_HASH,
                },
                matches: [],
              },
              helperGroups: [],
            },
          ],
        }),
      ),
    );
    const { container } = render(<GroupedSessionsSection variant="sessions" heading="grouped sessions" />);
    const groupRow = await waitFor(() => {
      const el = container.querySelector('[data-row-kind="group"]');
      if (!el) throw new Error('grouped header row not rendered');
      return el;
    });
    expect(isInsideMaskedElement(container.querySelector('h2')!, MaskMode.Masked)).toBe(false);
    return within(groupRow as HTMLElement).getByText(c.expectedText);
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

  'all-sessions-row-project': async (c) => {
    const { container } = render(
      <AllSessions
        sessions={[
          {
            id: 'all-sess-proj-1',
            harness: Harness.ClaudeCode,
            startTime: '2026-08-12T14:20:00.000Z',
            durationMins: 4,
            toolCallCount: 0,
            totalTokens: 1000,
            turnCount: 2,
            project: `/Users/alice/work/${c.expectedText}`,
            projectHash: ALPHA_HASH,
            preview: 'Session preview',
          },
        ]}
      />,
    );
    expect(isInsideMaskedElement(container.querySelectorAll('thead th')[1]!, MaskMode.Masked)).toBe(false);
    return screen.getByText(c.expectedText);
  },

  'all-sessions-row-owner': async (c) => {
    render(
      <AllSessions
        sessions={[
          {
            id: 'all-sess-owner-1',
            harness: Harness.ClaudeCode,
            startTime: '2026-08-12T14:20:00.000Z',
            durationMins: 4,
            toolCallCount: 0,
            totalTokens: 1000,
            turnCount: 2,
            project: 'alpha',
            projectHash: ALPHA_HASH,
            preview: 'Owned session preview',
            owner: {
              kind: LocalArtifactIdentityKind.Village,
              villageUrl: 'https://village.example',
              userId: '11111111-1111-4111-8111-111111111111',
              username: 'AliceExample',
            },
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
              projectHash: '' as ProjectHash,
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
    expect(screen.queryByRole('link', { name: c.expectedText })).toBeNull();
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
              projectHash: '' as ProjectHash,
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
    expect(screen.queryByRole('link', { name: c.expectedText })).toBeNull();
    return screen.getByText(c.expectedText);
  },

  'home-root-session-owner': async (c) => {
    render(
      <RootSessionList
        rows={[
          {
            sync: {
              id: 'root-owner-1',
              harness: Harness.ClaudeCode,
              hostSlug: '',
              model: '',
              previouslyPushed: false,
              projectName: 'alpha-project',
              projectHash: '' as ProjectHash,
              startTime: '2026-08-12T14:20:00.000Z',
              durationMs: BigInt(60_000),
              totalTokens: 1000,
              turnCount: 2,
              syncStatus: SyncStatus.New,
              owner: {
                kind: LocalArtifactIdentityKind.Village,
                villageUrl: 'https://village.example',
                userId: '11111111-1111-4111-8111-111111111111',
                username: 'AliceExample',
              },
            },
            publication: { state: LocalPublicationState.Unpublished, autoPublish: false, outsideSelection: false, sessionId: 'root-owner-1' },
          },
        ]}
        titles={new Map([['root-owner-1', 'Owned session']])}
        previews={new Map([['root-owner-1', 'Owned session']])}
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
    expect(screen.queryByRole('link', { name: c.expectedText })).toBeNull();
    return screen.getByText(c.expectedText);
  },

  'home-root-session-project': async (c) => {
    const { container } = render(
      <RootSessionList
        rows={[
          {
            sync: {
              id: 'root-proj-1',
              harness: Harness.ClaudeCode,
              hostSlug: '',
              model: '',
              previouslyPushed: false,
              projectName: `/Users/alice/work/${c.expectedText}`,
              projectHash: ALPHA_HASH,
              startTime: '2026-08-12T14:20:00.000Z',
              durationMs: BigInt(60_000),
              totalTokens: 1000,
              turnCount: 2,
              syncStatus: SyncStatus.New,
            },
            publication: { state: LocalPublicationState.Unpublished, autoPublish: false, outsideSelection: false, sessionId: 'root-proj-1' },
          },
        ]}
        titles={new Map([['root-proj-1', 'Project cell session']])}
        previews={new Map([['root-proj-1', 'Project cell session']])}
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
          visibleColumns: [HomeColumn.Session, HomeColumn.Project],
          collapsed: [],
        }}
        total={1}
        onViewStateChange={() => {}}
        onPageChange={() => {}}
        onPageSizeChange={() => {}}
      />,
    );
    expect(isInsideMaskedElement(container.querySelectorAll('thead th')[1]!, MaskMode.Masked)).toBe(false);
    return screen.getByText(c.expectedText);
  },

  'home-root-session-child-project': async (c) => {
    const childTitle = 'Child session';
    render(
      <RootSessionList
        rows={[
          {
            sync: {
              id: 'root-proj-1',
              harness: Harness.ClaudeCode,
              hostSlug: '',
              model: '',
              previouslyPushed: false,
              projectName: '/Users/alice/work/alpha-project',
              projectHash: ALPHA_HASH,
              startTime: '2026-08-12T14:20:00.000Z',
              durationMs: BigInt(60_000),
              totalTokens: 1000,
              turnCount: 2,
              syncStatus: SyncStatus.New,
            },
            publication: { state: LocalPublicationState.Unpublished, autoPublish: false, outsideSelection: false, sessionId: 'root-proj-1' },
          },
        ]}
        childGroups={new Map([['root-proj-1', [
          {
            sync: {
              id: 'root-child-1',
              harness: Harness.ClaudeCode,
              hostSlug: '',
              model: '',
              previouslyPushed: false,
              projectName: `/Users/alice/work/${c.expectedText}`,
              projectHash: 'b'.repeat(64) as ProjectHash,
              startTime: '2026-08-12T14:20:00.000Z',
              durationMs: BigInt(60_000),
              totalTokens: 1000,
              turnCount: 2,
              syncStatus: SyncStatus.New,
              parentSessionId: 'root-proj-1',
            },
            publication: { state: LocalPublicationState.Unpublished, autoPublish: false, outsideSelection: false, sessionId: 'root-child-1' },
          },
        ]]])}
        titles={new Map([['root-proj-1', 'Parent session'], ['root-child-1', childTitle]])}
        previews={new Map()}
        home={{
          rootPage: null,
          previousPage: null,
          children: new Map(),
          expanded: new Set(['root-proj-1']),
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
          groupBy: HomeGroupBy.Project,
          visibleColumns: [HomeColumn.Session, HomeColumn.Project],
          collapsed: [],
        }}
        total={1}
        onViewStateChange={() => {}}
        onPageChange={() => {}}
        onPageSizeChange={() => {}}
      />,
    );
    expect(isInsideMaskedElement(screen.getByText(childTitle), MaskMode.Masked)).toBe(true);
    return screen.getByText(c.expectedText);
  },

  'home-root-session-group-header': async (c) => {
    const { container } = render(
      <RootSessionList
        rows={[
          {
            sync: {
              id: 'root-hdr-1',
              harness: Harness.ClaudeCode,
              hostSlug: '',
              model: '',
              previouslyPushed: false,
              projectName: `/Users/alice/work/${c.expectedText}`,
              projectHash: ALPHA_HASH,
              startTime: '2026-08-12T14:20:00.000Z',
              durationMs: BigInt(60_000),
              totalTokens: 1000,
              turnCount: 2,
              syncStatus: SyncStatus.New,
            },
            publication: { state: LocalPublicationState.Unpublished, autoPublish: false, outsideSelection: false, sessionId: 'root-hdr-1' },
          },
        ]}
        titles={new Map([['root-hdr-1', 'Group header session']])}
        previews={new Map([['root-hdr-1', 'Group header session']])}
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
          groupBy: HomeGroupBy.Project,
          visibleColumns: [HomeColumn.Session, HomeColumn.Project],
          collapsed: [],
        }}
        total={1}
        onViewStateChange={() => {}}
        onPageChange={() => {}}
        onPageSizeChange={() => {}}
      />,
    );
    const groupRow = container.querySelector('[data-row-kind="group"]') as HTMLElement | null;
    expect(groupRow).not.toBeNull();
    return within(groupRow!).getByText(c.expectedText);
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

  'home-choice-menu-name': async (c) => {
    const user = userEvent.setup();
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = new URL(String(input), 'http://localhost');
        if (!url.searchParams.has('page') && url.pathname === LocalRoute.ListSyncSessionsGrouped.pattern) {
          return jsonResponse({
            projects: [{ projectHash: ALPHA_HASH, projectName: c.expectedText }],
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
    const { container } = render(
      <PublishProvider>
        <HomePage />
      </PublishProvider>,
    );
    const filtersBtn = await waitFor(() => {
      const btn = container.querySelector('.home-filters-menu button');
      if (!btn) throw new Error('filters button not rendered');
      return btn;
    });
    await user.click(filtersBtn);
    const projectRadioRows = container.querySelectorAll('[role="menuitemradio"]');
    const allProjectsRow = [...projectRadioRows].find((node) => node.getAttribute('aria-label') === null);
    expect(allProjectsRow).not.toBeUndefined();
    expect(isInsideMaskedElement(allProjectsRow!, MaskMode.Masked)).toBe(false);
    return screen.findByText(c.expectedText);
  },

  'home-choice-menu-path': async (c) => {
    const user = userEvent.setup();
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = new URL(String(input), 'http://localhost');
        if (!url.searchParams.has('page') && url.pathname === LocalRoute.ListSyncSessionsGrouped.pattern) {
          return jsonResponse({
            projects: [{ projectHash: ALPHA_HASH, projectName: c.expectedText }],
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
    const { container } = render(
      <PublishProvider>
        <HomePage />
      </PublishProvider>,
    );
    const filtersBtn = await waitFor(() => {
      const btn = container.querySelector('.home-filters-menu button');
      if (!btn) throw new Error('filters button not rendered');
      return btn;
    });
    await user.click(filtersBtn);
    const pathEl = await screen.findByText(c.expectedText);
    expect(pathEl.className).toContain('choice-menu-path');
    assertMaskedWithCategory(screen.getByText(displayProject(c.expectedText)), c.category);
    return pathEl;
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

  'command-palette-location': async (c) => {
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
                    id: 'cmd-loc-1',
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
                      sessionId: 'cmd-loc-1',
                      snippet: 'Palette location hit',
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
              sessionId: 'cmd-loc-1',
              locationLabel: c.expectedText,
              repositoryLocationId: 'loc-1',
              branch: '',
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
    const locEl = await screen.findByText(c.expectedText);
    const annotation = locEl.parentElement!;
    expect(isInsideMaskedElement(annotation.querySelectorAll('span')[2]!, MaskMode.Masked)).toBe(false);
    return locEl;
  },

  'command-palette-branch': async (c) => {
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
                    id: 'cmd-br-1',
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
                      sessionId: 'cmd-br-1',
                      snippet: 'Palette branch hit',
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
              sessionId: 'cmd-br-1',
              locationLabel: 'alpha-workspace',
              repositoryLocationId: 'loc-1',
              branch: c.expectedText,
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

  'breadcrumbs-project-crumb': async (c) => {
    const { container } = render(
      <Breadcrumbs
        items={[
          { label: 'home', href: '/' },
          { label: 'linked-secret', href: '/map/1', maskCategory: MaskCategory.TranscriptContent },
          { label: c.expectedText, maskCategory: MaskCategory.TranscriptContent },
        ]}
      />,
    );
    const links = container.querySelectorAll('nav a');
    expect(isInsideMaskedElement(links[0]!, MaskMode.Masked)).toBe(false);
    assertMaskedWithCategory(links[1]!, c.category);
    return screen.getByText(c.expectedText);
  },

  'map-rail-project-name': async (c) => {
    const { container } = render(
      <ProjectRail
        projectHash={MAP_PROJECT_HASH}
        projectName={c.expectedText}
        sessions={[]}
        coverage={null}
        recentTasks={[]}
        recentTasksError={null}
        nowMs={Date.now()}
      />,
    );
    const paragraphs = container.querySelectorAll('p');
    expect(isInsideMaskedElement(paragraphs[1]!, MaskMode.Masked)).toBe(false);
    return screen.getByText(c.expectedText);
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

  'map-rail-task-modules': async (c) => {
    render(
      <ProjectRail
        projectHash={MAP_PROJECT_HASH}
        projectName="alpha-project"
        sessions={[]}
        coverage={null}
        recentTasks={[
          makeTask({
            title: 'Task title',
            editedFiles: [`${c.expectedText}/file.go`],
            sessionId: 'map-sess-mod-1',
            entryIndex: 1,
          }),
        ]}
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

  'map-rail-node-leaf': async (c) => {
    render(
      <NodeRail
        projectHash={MAP_PROJECT_HASH}
        projectName="alpha-project"
        nodeId={`internal/${c.expectedText}`}
        detail={{
          ...NODE_DETAIL,
          path: `internal/${c.expectedText}`,
          shapedBy: [],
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

  'map-rail-node-path': async (c) => {
    render(
      <NodeRail
        projectHash={MAP_PROJECT_HASH}
        projectName="alpha-project"
        nodeId={c.expectedText}
        detail={{
          ...NODE_DETAIL,
          path: c.expectedText,
          shapedBy: [],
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

  'map-rail-connection-path': async (c) => {
    render(
      <NodeRail
        projectHash={MAP_PROJECT_HASH}
        projectName="alpha-project"
        nodeId="internal/ingest"
        detail={{
          ...NODE_DETAIL,
          dependsOn: [c.expectedText],
          usedBy: [],
          shapedBy: [],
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

  'map-rail-coupling-path': async (c) => {
    render(
      <NodeRail
        projectHash={MAP_PROJECT_HASH}
        projectName="alpha-project"
        nodeId="internal/ingest"
        detail={{
          ...NODE_DETAIL,
          dependsOn: [],
          usedBy: [],
          shapedBy: [],
          recentCommits: [],
        }}
        error={null}
        sessions={[]}
        coupling={[{ id: c.expectedText, taskCount: 3 }]}
        onSelectNode={() => {}}
        onClose={() => {}}
        nowMs={Date.now()}
      />,
    );
    return screen.getByText(c.expectedText);
  },

  'map-rail-commit-hash': async (c) => {
    render(
      <NodeRail
        projectHash={MAP_PROJECT_HASH}
        projectName="alpha-project"
        nodeId="internal/ingest"
        detail={{
          ...NODE_DETAIL,
          shapedBy: [],
          recentCommits: [makeCommitRef(c.expectedText, 'commit msg', Date.now(), [])],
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

  'review-change-graph-open-lines-dormant': async (c) => {
    render(
      <ChangeGraph
        projectHash={ALPHA_HASH}
        projectName="alpha-project"
        payload={{
          ...REVIEW_LIST_PAYLOAD,
          changes: [
            {
              branch: c.expectedText,
              aheadCount: 2,
              behindCount: 0,
              filesChanged: 3,
              sessionCount: 1,
              taskCount: 2,
              newEdges: 0,
              removedEdges: 0,
              violations: 0,
              merged: false,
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

  'review-change-detail-structure-dormant': async (c) => {
    const user = userEvent.setup();
    const { container } = render(
      <LegacyChangeDetail
        projectHash={ALPHA_HASH}
        projectName="alpha-project"
        branch="feat/x"
        payload={CHANGE_DETAIL_PAYLOAD}
      />,
    );
    const toggle = container.querySelector('#review-structure button[aria-expanded]');
    expect(toggle).not.toBeNull();
    await user.click(toggle!);
    return screen.getByRole('application', { name: c.expectedText });
  },

  'review-change-detail-conversation-peek-dormant': async (c) => {
    const { container } = render(
      <LegacyChangeDetail
        projectHash={ALPHA_HASH}
        projectName="alpha-project"
        branch="feat/x"
        payload={{
          ...CHANGE_DETAIL_PAYLOAD,
          files: [{ path: 'src/peek-file.ts', status: 'M', linesAdded: 4, linesRemoved: 1 }],
          work: [
            {
              sessionId: 'peek-sess-1',
              title: 'Conversation peek session',
              harness: Harness.ClaudeCode,
              binding: ChangeBinding.Bound,
              tasks: [
                {
                  sessionId: 'peek-sess-1',
                  entryIndex: 1,
                  title: c.expectedText,
                  editedFiles: ['src/peek-file.ts'],
                  readCount: 0,
                  readFiles: [],
                  retryLoop: false,
                  labels: [],
                },
              ],
            },
          ],
        }}
      />,
    );
    const filesSection = container.querySelector<HTMLElement>('#review-files')!;
    expect(filesSection).not.toBeNull();
    return within(filesSection).getByText(c.expectedText);
  },

  'review-change-detail-unrecorded-commits-dormant': async (c) => {
    const { container } = render(
      <LegacyChangeDetail
        projectHash={ALPHA_HASH}
        projectName="alpha-project"
        branch="feat/x"
        payload={{
          ...CHANGE_DETAIL_PAYLOAD,
          unrecordedCommits: [
            {
              hash: 'abc1234def567890',
              subject: c.expectedText,
              hasSession: false,
              sessionIds: [],
              associations: [],
            },
          ],
        }}
      />,
    );
    const workSection = container.querySelector<HTMLElement>('#review-work')!;
    expect(workSection).not.toBeNull();
    return within(workSection).getByText(c.expectedText);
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

  'map-page-composition': async (c) => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = new URL(String(input), 'http://localhost');
        if (url.pathname.endsWith('/tasks')) {
          return jsonResponse(TASKS);
        }
        if (url.pathname.includes('/review/')) {
          return jsonResponse(REVIEW);
        }
        return jsonResponse({ ...GRAPH, generatedAtMs: Number(GRAPH.generatedAtMs) });
      }),
    );
    render(<MapShell projectHash={MAP_PROJECT_HASH} projectName="secret-project" />);
    return screen.findByLabelText(c.expectedText);
  },

  'map-page-at-commit': async (c) => {
    const user = userEvent.setup();
    envState.wsChannel = () => ({
      sessions: [
        makeMapSession({
          id: 'map-commit-sess',
          projectHash: MAP_PROJECT_HASH,
          startTime: new Date().toISOString(),
        }),
      ],
    });
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = new URL(String(input), 'http://localhost');
        if (url.pathname.endsWith('/tasks')) {
          return jsonResponse(TASKS);
        }
        if (url.pathname.includes('/review/')) {
          return jsonResponse({
            ...REVIEW,
            recentCommits: [makeCommitRef(`${c.expectedText}9999`, 'scrubbed commit', Date.now() - 86_400_000, [])],
          });
        }
        return jsonResponse({ ...GRAPH, generatedAtMs: Number(GRAPH.generatedAtMs), atCommit: `${c.expectedText}9999` });
      }),
    );
    const { container } = render(<MapShell projectHash={MAP_PROJECT_HASH} projectName="secret-project" />);
    const scrubButtons = await waitFor(() => {
      const btns = container.querySelectorAll<HTMLButtonElement>('[aria-label^="Session activity:"] button');
      if (btns.length === 0) throw new Error('scrub buttons not rendered');
      return btns;
    });
    await user.click(scrubButtons[0]);
    return screen.findByText(c.expectedText);
  },

  'map-page-heading': async (c) => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = new URL(String(input), 'http://localhost');
        if (url.pathname.endsWith('/tasks')) {
          return jsonResponse(TASKS);
        }
        if (url.pathname.includes('/review/')) {
          return jsonResponse(REVIEW);
        }
        return jsonResponse({ ...GRAPH, generatedAtMs: Number(GRAPH.generatedAtMs) });
      }),
    );
    const { container } = render(<MapPageClient projectHash={MAP_PROJECT_HASH} />);
    const heading = await screen.findByRole('heading', { level: 1, name: c.expectedText });
    const nav = container.querySelector('nav.crumb')!;
    expect(nav).not.toBeNull();
    const links = nav.querySelectorAll('a');
    expect(isInsideMaskedElement(links[0]!, MaskMode.Masked)).toBe(false);
    expect(isInsideMaskedElement(links[1]!, MaskMode.Masked)).toBe(false);
    assertMaskedWithCategory(within(nav as HTMLElement).getByText(c.expectedText), c.category);
    return heading;
  },

  'project-picker-name-linked': async (c) => {
    render(
      <ProjectPicker
        destination="map"
        rows={[
          {
            name: c.expectedText,
            hash: ALPHA_HASH,
            sessions: 3,
            recordedFiles: 2,
            totalFiles: 5,
            lastWorkMs: Date.now() - 60_000,
            openChanges: 1,
          },
        ]}
      />,
    );
    return screen.getByText(c.expectedText);
  },

  'project-picker-name-unlinked': async (c) => {
    const { container } = render(
      <ProjectPicker
        destination="map"
        rows={[
          {
            name: c.expectedText,
            hash: null,
            sessions: 1,
            recordedFiles: null,
            totalFiles: null,
            lastWorkMs: null,
            openChanges: null,
          },
        ]}
      />,
    );
    const unavailableEl = container.querySelector('.opacity-60 span > span:nth-child(2)');
    expect(unavailableEl).not.toBeNull();
    expect(isInsideMaskedElement(unavailableEl!, MaskMode.Masked)).toBe(false);
    return screen.getByText(c.expectedText);
  },

  'timestrip-default-branch': async (c) => {
    render(
      <TimeStrip
        days={[{ date: '2026-08-12', sessions: 2 }]}
        defaultBranch={c.expectedText}
        branches={[{ name: 'feat/other', aheadCount: 1 }]}
      />,
    );
    return screen.getByText(c.expectedText);
  },

  'timestrip-branch-chip': async (c) => {
    render(
      <TimeStrip
        days={[{ date: '2026-08-12', sessions: 2 }]}
        defaultBranch="main"
        branches={[{ name: c.expectedText, aheadCount: 3 }]}
      />,
    );
    return screen.getByText(c.expectedText);
  },

  'analytics-project-key': async (c) => {
    envState.wsChannel = () => ({
      sessions: [
        {
          id: 'analytics-sess-1',
          harness: 'claude-code',
          startTime: new Date().toISOString(),
          project: c.expectedText,
          durationMins: 15,
          totalTokens: 1200,
          outputTokens: 300,
          turnCount: 4,
          toolCallCount: 2,
        },
      ],
    });
    render(<AnalyticsPageClient />);
    return screen.findByText(c.expectedText);
  },

  'settings-user-email': async (c) => {
    const response = loadSettingsResponse();
    const emailSetting = response.settings.find((s) => s.key === 'user.email')!;
    emailSetting.value = c.expectedText;
    emailSetting.effective = c.expectedText;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = new URL(String(input), 'http://localhost');
        if (url.pathname === LocalRoute.GetSyncAuth.pattern) return jsonResponse({ authenticated: false });
        return jsonResponse(response);
      }),
    );
    const { container } = render(<SettingsPageClient section="advanced" />);
    const valueEl = await screen.findByText(c.expectedText);
    const row = container.querySelector('[data-setting-keys="user.email"]')!;
    expect(isInsideMaskedElement(row.querySelector('.srow-label')!, MaskMode.Masked)).toBe(false);
    expect(isInsideMaskedElement(row.querySelector('.srow-edit')!, MaskMode.Masked)).toBe(false);
    return valueEl;
  },

  'settings-source-paths': async (c) => {
    const user = userEvent.setup();
    const response = loadSettingsResponse();
    const pathsSetting = response.settings.find((s) => s.key === 'sources.claude-code.paths')!;
    pathsSetting.value = [c.expectedText];
    pathsSetting.effective = [c.expectedText];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = new URL(String(input), 'http://localhost');
        if (url.pathname === LocalRoute.GetSyncAuth.pattern) return jsonResponse({ authenticated: false });
        return jsonResponse(response);
      }),
    );
    const { container } = render(<SettingsPageClient section="sources" />);
    const row = await waitFor(() => {
      const found = container.querySelector('[data-setting-keys="sources.claude-code.paths"]');
      if (!found) throw new Error('sources.claude-code.paths row not rendered');
      return found;
    });
    expect(isInsideMaskedElement(row.querySelector('.srow-label')!, MaskMode.Masked)).toBe(false);
    await user.click(row.querySelector('.srow-edit')!);
    const input = row.querySelector<HTMLInputElement>('.srow-input')!;
    expect(input).not.toBeNull();
    expect(input.value).toBe(c.expectedText);
    expect(isInsideMaskedElement(row.querySelector('.srow-save')!, MaskMode.Masked)).toBe(false);
    expect(isInsideMaskedElement(row.querySelector('.srow-cancel')!, MaskMode.Masked)).toBe(false);
    return input;
  },

  'settings-readonly-masked': async (c) => {
    const { container } = render(
      <SettingKeyRow
        setting={{
          key: 'sources.claude-code.paths',
          kind: LocalSettingKind.StringList,
          value: [c.expectedText],
          effective: [c.expectedText],
          editable: false,
          inPeasantConfig: true,
        }}
        onSaved={() => {}}
        maskCategory={MaskCategory.SensitiveInputs}
      />,
    );
    const row = container.querySelector('[data-setting-keys="sources.claude-code.paths"]')!;
    expect(isInsideMaskedElement(row.querySelector('.srow-label')!, MaskMode.Masked)).toBe(false);
    return screen.getByText(c.expectedText);
  },

  'settings-overridden-help': async (c) => {
    const { container } = render(
      <SettingKeyRow
        setting={{
          key: 'user.email',
          kind: LocalSettingKind.String,
          value: c.expectedText,
          effective: 'effective@acme.internal',
          editable: true,
          inPeasantConfig: true,
        }}
        onSaved={() => {}}
        maskCategory={MaskCategory.SensitiveInputs}
      />,
    );
    const row = container.querySelector('[data-setting-keys="user.email"]')!;
    expect(isInsideMaskedElement(row.querySelector('.srow-label')!, MaskMode.Masked)).toBe(false);
    expect(isInsideMaskedElement(row.querySelector('.srow-help')!, MaskMode.Masked)).toBe(false);
    return screen.getByText((text) => text.includes(`config.yaml says "${c.expectedText}"`));
  },

  'settings-masked-text-error': async (c) => {
    const user = userEvent.setup();
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => jsonResponse({ error: c.expectedText }, 400)),
    );
    const { container } = render(
      <SettingKeyRow
        setting={{
          key: 'user.email',
          kind: LocalSettingKind.String,
          value: 'alice@acme.internal',
          effective: 'alice@acme.internal',
          editable: true,
          inPeasantConfig: true,
        }}
        onSaved={() => {}}
        maskCategory={MaskCategory.SensitiveInputs}
      />,
    );
    const row = container.querySelector('[data-setting-keys="user.email"]')!;
    await user.click(row.querySelector('.srow-edit')!);
    fireEvent.change(row.querySelector('.srow-input')!, { target: { value: 'bad-value' } });
    await user.click(row.querySelector('.srow-save')!);
    const alert = await screen.findByRole('alert');
    expect(alert.textContent).toBe(c.expectedText);
    expect(isInsideMaskedElement(row.querySelector('.srow-label')!, MaskMode.Masked)).toBe(false);
    expect(isInsideMaskedElement(row.querySelector('.srow-status')!, MaskMode.Masked)).toBe(false);
    return alert;
  },

  'settings-non-text-masked': async (c) => {
    const setting: LocalSetting = {
      key: 'display.theme',
      kind: LocalSettingKind.Choice,
      value: c.expectedText,
      effective: c.expectedText,
      options: [c.expectedText, 'light'],
      editable: true,
      inPeasantConfig: true,
    };
    const { container } = render(
      <SettingKeyRow setting={setting} onSaved={() => {}} maskCategory={MaskCategory.SensitiveInputs} />,
    );
    const select = container.querySelector<HTMLSelectElement>('select')!;
    expect(select.value).toBe(c.expectedText);
    return select;
  },

  'settings-village-username': async (c) => {
    const { container } = render(
      <VillageAccountRow
        auth={{ authenticated: true, username: c.expectedText.slice(1) }}
        onLoggedOut={() => {}}
      />,
    );
    expect(isInsideMaskedElement(container.querySelector('.srow-label')!, MaskMode.Masked)).toBe(false);
    return screen.getByText(c.expectedText);
  },

  'settings-village-other-server': async (c) => {
    const { container } = render(
      <VillageAccountRow
        auth={{ authenticated: true, username: 'alice-dev', villageUrl: `https://${c.expectedText}` }}
        onLoggedOut={() => {}}
      />,
    );
    expect(isInsideMaskedElement(container.querySelector('.stg-server')!, MaskMode.Masked)).toBe(false);
    return screen.getByText(c.expectedText);
  },

  'settings-village-read-error': async (c) => {
    const { container } = render(
      <VillageAccountRow auth={null} readError={c.expectedText} onRetry={() => {}} onLoggedOut={() => {}} />,
    );
    expect(isInsideMaskedElement(container.querySelector('.srow-label')!, MaskMode.Masked)).toBe(false);
    return screen.getByRole('alert');
  },

  'settings-village-logout-error': async (c) => {
    const user = userEvent.setup();
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => jsonResponse({ error: c.expectedText }, 500)),
    );
    const { container } = render(
      <VillageAccountRow auth={{ authenticated: true, username: 'alice-dev' }} onLoggedOut={() => {}} />,
    );
    await user.click(container.querySelector('.srow-control button')!);
    const alert = await screen.findByRole('alert');
    expect(alert.textContent).toBe(c.expectedText);
    expect(isInsideMaskedElement(container.querySelector('.srow-status')!, MaskMode.Masked)).toBe(false);
    return alert;
  },

  'settings-custom-pattern-id': async (c) => {
    const { container } = render(
      <CustomPatterns
        setting={{
          key: 'redaction.custom_patterns',
          kind: LocalSettingKind.Structured,
          value: [{ id: c.expectedText, category: 'secrets', pattern: 'tok_[0-9]+', replacement: '<TOK>' }],
          effective: [{ id: c.expectedText, category: 'secrets', pattern: 'tok_[0-9]+', replacement: '<TOK>' }],
          editable: true,
          inPeasantConfig: true,
        }}
        onSaved={() => {}}
      />,
    );
    expect(isInsideMaskedElement(container.querySelector('.stg-block-head .srow-label')!, MaskMode.Masked)).toBe(false);
    expect(isInsideMaskedElement(container.querySelector('.stg-block-head button')!, MaskMode.Masked)).toBe(false);
    return screen.getByText(c.expectedText);
  },

  'settings-custom-pattern-regex': async (c) => {
    render(
      <CustomPatterns
        setting={{
          key: 'redaction.custom_patterns',
          kind: LocalSettingKind.Structured,
          value: [{ id: 'pat-1', category: 'secrets', pattern: c.expectedText, replacement: '<TOK>' }],
          effective: [{ id: 'pat-1', category: 'secrets', pattern: c.expectedText, replacement: '<TOK>' }],
          editable: true,
          inPeasantConfig: true,
        }}
        onSaved={() => {}}
      />,
    );
    return screen.getByText(c.expectedText);
  },

  'settings-custom-pattern-replacement': async (c) => {
    render(
      <CustomPatterns
        setting={{
          key: 'redaction.custom_patterns',
          kind: LocalSettingKind.Structured,
          value: [{ id: 'pat-1', category: 'secrets', pattern: 'tok_[0-9]+', replacement: c.expectedText }],
          effective: [{ id: 'pat-1', category: 'secrets', pattern: 'tok_[0-9]+', replacement: c.expectedText }],
          editable: true,
          inPeasantConfig: true,
        }}
        onSaved={() => {}}
      />,
    );
    return screen.getByText(c.expectedText);
  },

  'settings-custom-pattern-input': async (c) => {
    const user = userEvent.setup();
    const { container } = render(
      <CustomPatterns
        setting={{
          key: 'redaction.custom_patterns',
          kind: LocalSettingKind.Structured,
          value: [],
          effective: [],
          editable: true,
          inPeasantConfig: true,
        }}
        onSaved={() => {}}
      />,
    );
    await user.click(container.querySelector('.stg-block-head button')!);
    const inputs = container.querySelectorAll('.stg-form input');
    expect(inputs).toHaveLength(3);
    for (const fieldInput of inputs) {
      assertMaskedWithCategory(fieldInput, c.category);
    }
    fireEvent.change(inputs[0], { target: { value: c.expectedText } });
    expect(isInsideMaskedElement(container.querySelector('.stg-form button[type="submit"]')!, MaskMode.Masked)).toBe(false);
    return screen.getByDisplayValue(c.expectedText);
  },

  'settings-custom-pattern-error': async (c) => {
    const user = userEvent.setup();
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => jsonResponse({ error: c.expectedText }, 400)),
    );
    const { container } = render(
      <CustomPatterns
        setting={{
          key: 'redaction.custom_patterns',
          kind: LocalSettingKind.Structured,
          value: [],
          effective: [],
          editable: true,
          inPeasantConfig: true,
        }}
        onSaved={() => {}}
      />,
    );
    await user.click(container.querySelector('.stg-block-head button')!);
    const inputs = container.querySelectorAll('.stg-form input');
    fireEvent.change(inputs[0], { target: { value: 'pat-1' } });
    fireEvent.change(inputs[1], { target: { value: '[a-z' } });
    await user.click(container.querySelector('.stg-form button[type="submit"]')!);
    const alert = await screen.findByRole('alert');
    expect(alert.textContent).toBe(c.expectedText);
    expect(isInsideMaskedElement(container.querySelector('.stg-status-line .srow-status')!, MaskMode.Masked)).toBe(false);
    return alert;
  },

  'auto-publish-repo-name': async (c) => {
    const rule: AutoPublishRule = {
      id: 'rule-1',
      kind: AutoPublishRuleKind.Folder,
      match: '~/work/**',
      events: [AutoPublishEvent.PrePush],
      collectives: ['col-1'],
      repositories: [
        {
          path: '/home/alice/secret-repo',
          label: `github:${c.expectedText}`,
          hooks: [{ event: AutoPublishEvent.PrePush, status: AutoPublishHookStatus.Installed }],
        },
      ],
    };
    const { container } = render(
      <AutoPublishRules rules={[rule]} onRulesChange={() => {}} collectives={null} signedIn={false} />,
    );
    const details = container.querySelector('details.stg-rule-repos');
    if (details) (details as HTMLDetailsElement).open = true;
    return screen.getByText(c.expectedText);
  },

  'auto-publish-remedy-message': async (c) => {
    const rule: AutoPublishRule = {
      id: 'rule-1',
      kind: AutoPublishRuleKind.Folder,
      match: '~/work/**',
      events: [AutoPublishEvent.PrePush],
      collectives: ['col-1'],
      repositories: [
        {
          path: '/home/alice/secret-repo',
          label: 'github:acme/repo',
          hooks: [
            {
              event: AutoPublishEvent.PrePush,
              status: AutoPublishHookStatus.Blocked,
              remedy: { message: c.expectedText, snippet: 'peasant village push' },
            },
          ],
        },
      ],
    };
    const { container } = render(
      <AutoPublishRules rules={[rule]} onRulesChange={() => {}} collectives={null} signedIn={false} />,
    );
    const details = container.querySelector('details.stg-rule-repos');
    if (details) (details as HTMLDetailsElement).open = true;
    return screen.getByText(c.expectedText);
  },

  'auto-publish-remedy-snippet': async (c) => {
    const rule: AutoPublishRule = {
      id: 'rule-1',
      kind: AutoPublishRuleKind.Folder,
      match: '~/work/**',
      events: [AutoPublishEvent.PrePush],
      collectives: ['col-1'],
      repositories: [
        {
          path: '/home/alice/secret-repo',
          label: 'github:acme/repo',
          hooks: [
            {
              event: AutoPublishEvent.PrePush,
              status: AutoPublishHookStatus.Blocked,
              remedy: { message: 'blocked hook', snippet: `peasant village push ${c.expectedText}` },
            },
          ],
        },
      ],
    };
    const { container } = render(
      <AutoPublishRules rules={[rule]} onRulesChange={() => {}} collectives={null} signedIn={false} />,
    );
    const details = container.querySelector('details.stg-rule-repos');
    if (details) (details as HTMLDetailsElement).open = true;
    expect(isInsideMaskedElement(container.querySelector('.stg-snippet button')!, MaskMode.Masked)).toBe(false);
    return screen.getByText((text) => text.includes(c.expectedText));
  },

  'auto-publish-install-preview-collectives': async (c) => {
    const rule: AutoPublishRule = {
      id: 'rule-1',
      kind: AutoPublishRuleKind.Folder,
      match: '~/work/**',
      events: [AutoPublishEvent.PrePush],
      collectives: ['col-1'],
      repositories: [
        {
          path: '/home/alice/secret-repo',
          hooks: [{ event: AutoPublishEvent.PrePush, status: AutoPublishHookStatus.Absent }],
        },
      ],
    };
    const { container } = render(
      <AutoPublishRules
        rules={[rule]}
        onRulesChange={() => {}}
        collectives={new Map([['col-1', c.expectedText]])}
        signedIn
      />,
    );
    const preview = container.querySelector<HTMLDetailsElement>('details.stg-install-preview')!;
    preview.open = true;
    return within(preview).getByText(c.expectedText);
  },

  'auto-publish-install-preview-uninstall': async (c) => {
    const rule: AutoPublishRule = {
      id: 'rule-1',
      kind: AutoPublishRuleKind.Folder,
      match: '~/work/**',
      events: [AutoPublishEvent.PrePush],
      collectives: ['col-1'],
      repositories: [
        {
          path: '/home/alice/secret-repo',
          hooks: [{ event: AutoPublishEvent.PrePush, status: AutoPublishHookStatus.Absent }],
        },
      ],
    };
    const { container } = render(
      <AutoPublishRules rules={[rule]} onRulesChange={() => {}} collectives={null} signedIn={false} />,
    );
    const preview = container.querySelector<HTMLDetailsElement>('details.stg-install-preview')!;
    preview.open = true;
    return within(preview).getByText(c.expectedText);
  },

  'auto-publish-rule-match': async (c) => {
    const rule: AutoPublishRule = {
      id: 'rule-1',
      kind: AutoPublishRuleKind.Folder,
      match: c.expectedText,
      events: [AutoPublishEvent.PrePush],
      collectives: ['col-1'],
      repositories: [],
    };
    render(<AutoPublishRules rules={[rule]} onRulesChange={() => {}} collectives={null} signedIn={false} />);
    expect(isInsideMaskedElement(screen.getByRole('switch'), MaskMode.Masked)).toBe(false);
    return screen.getByText(c.expectedText);
  },

  'auto-publish-rule-collectives': async (c) => {
    const rule: AutoPublishRule = {
      id: 'rule-1',
      kind: AutoPublishRuleKind.Folder,
      match: '~/work/**',
      events: [AutoPublishEvent.PrePush],
      collectives: ['col-1'],
      repositories: [],
    };
    render(
      <AutoPublishRules
        rules={[rule]}
        onRulesChange={() => {}}
        collectives={new Map([['col-1', c.expectedText]])}
        signedIn
      />,
    );
    return screen.getByText(c.expectedText);
  },

  'auto-publish-removal-note': async (c) => {
    const user = userEvent.setup();
    const rule: AutoPublishRule = {
      id: 'rule-1',
      kind: AutoPublishRuleKind.Folder,
      match: c.expectedText,
      events: [AutoPublishEvent.PrePush],
      collectives: ['col-1'],
      repositories: [],
    };
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => jsonResponse({ id: 'rule-1', repositories: [] })),
    );
    const { container } = render(
      <AutoPublishRules rules={[rule]} onRulesChange={() => {}} collectives={null} signedIn={false} />,
    );
    await user.click(container.querySelector('.stg-rule-foot button')!);
    const menuItems = await screen.findAllByRole('menuitem');
    await user.click(menuItems[menuItems.length - 1]);
    const status = await screen.findByRole('status');
    return within(status).getByText(c.expectedText);
  },

  'auto-publish-pending-matches': async (c) => {
    const rule: AutoPublishRule = {
      id: 'rule-1',
      kind: AutoPublishRuleKind.Folder,
      match: c.expectedText,
      events: [AutoPublishEvent.PrePush],
      collectives: ['col-1'],
      repositories: [
        {
          path: '/home/alice/secret-repo',
          hooks: [{ event: AutoPublishEvent.PrePush, status: AutoPublishHookStatus.Absent }],
        },
      ],
    };
    const { container } = render(
      <AutoPublishRules rules={[rule]} onRulesChange={() => {}} collectives={null} signedIn={false} />,
    );
    const pendingList = container.querySelector<HTMLElement>('.stg-install ul.stg-repos')!;
    expect(pendingList).not.toBeNull();
    return within(pendingList).getByText(c.expectedText);
  },

  'auto-publish-installing-repo': async (c) => {
    const user = userEvent.setup();
    const rule: AutoPublishRule = {
      id: 'rule-1',
      kind: AutoPublishRuleKind.Folder,
      match: '~/work/**',
      events: [AutoPublishEvent.PrePush],
      collectives: ['col-1'],
      repositories: [
        {
          path: '/home/alice/secret-repo',
          label: `github:${c.expectedText}`,
          hooks: [{ event: AutoPublishEvent.PrePush, status: AutoPublishHookStatus.Absent }],
        },
      ],
    };
    vi.stubGlobal(
      'fetch',
      vi.fn(() => new Promise<Response>(() => {})),
    );
    const { container } = render(
      <AutoPublishRules rules={[rule]} onRulesChange={() => {}} collectives={null} signedIn={false} />,
    );
    await user.click(container.querySelector('.stg-install-actions button')!);
    const progress = document.querySelector('.stg-progress') as HTMLElement;
    expect(progress).not.toBeNull();
    return within(progress).findByText(c.expectedText);
  },

  'auto-publish-install-error': async (c) => {
    const user = userEvent.setup();
    const rule: AutoPublishRule = {
      id: 'rule-1',
      kind: AutoPublishRuleKind.Folder,
      match: '~/work/**',
      events: [AutoPublishEvent.PrePush],
      collectives: ['col-1'],
      repositories: [
        {
          path: '/home/alice/secret-repo',
          label: 'github:acme/repo',
          hooks: [{ event: AutoPublishEvent.PrePush, status: AutoPublishHookStatus.Absent }],
        },
      ],
    };
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => jsonResponse({ error: c.expectedText }, 500)),
    );
    const { container } = render(
      <AutoPublishRules rules={[rule]} onRulesChange={() => {}} collectives={null} signedIn={false} />,
    );
    await user.click(container.querySelector('.stg-install-actions button')!);
    return screen.findByText(c.expectedText);
  },

  'auto-publish-draft-match-input': async (c) => {
    const user = userEvent.setup();
    const { container } = render(
      <AutoPublishRules rules={[]} onRulesChange={() => {}} collectives={null} signedIn={false} />,
    );
    await user.click(container.querySelector('.stg-add button')!);
    const input = container.querySelector('.stg-form input')!;
    fireEvent.change(input, { target: { value: c.expectedText } });
    return screen.getByDisplayValue(c.expectedText);
  },

  'auto-publish-collectives-error': async (c) => {
    const user = userEvent.setup();
    const { container } = render(
      <AutoPublishRules
        rules={[]}
        onRulesChange={() => {}}
        collectives={null}
        collectivesError={c.expectedText}
        signedIn
      />,
    );
    await user.click(container.querySelector('.stg-add button')!);
    const alert = screen.getByRole('alert');
    expect(isInsideMaskedElement(alert, MaskMode.Masked)).toBe(false);
    return screen.getByText(c.expectedText);
  },

  'auto-publish-draft-collective-name': async (c) => {
    const user = userEvent.setup();
    const { container } = render(
      <AutoPublishRules
        rules={[]}
        onRulesChange={() => {}}
        collectives={new Map([['col-1', c.expectedText]])}
        signedIn
      />,
    );
    await user.click(container.querySelector('.stg-add button')!);
    expect(isInsideMaskedElement(container.querySelector('.stg-form button[type="submit"]')!, MaskMode.Masked)).toBe(false);
    return screen.getByText(c.expectedText);
  },

  'kickstart-conflict-scalar': async (c) => {
    const session: KickstartSession = {
      id: 'ks-1',
      scope: KickstartScope.Full,
      revision: 1,
      openedAt: '2026-08-12T00:00:00Z',
      stops: [
        {
          key: 'identity',
          kind: KickstartStopKind.Config,
          title: 'Identity',
          visible: true,
          intro: null,
          hints: [],
          fields: [],
          summary: null,
          diff: null,
        },
      ],
      connect: { offered: false, afterStop: null, prompt: null, skip: null },
      scan: {
        state: KickstartScanState.Done,
        phase: null,
        notice: null,
        done: 0,
        total: 0,
        error: null,
        lockedNodes: 0,
        droppedSelections: 0,
        droppedLabels: [],
      },
      village: { connected: false, url: null, userId: null },
      conflicts: [],
    };
    const { container } = render(
      <ConflictPane
        copy={kickstartCopy(KickstartScope.Full)}
        session={session}
        rows={[
          {
            field: 'user.email',
            stop: 'identity',
            label: 'your email',
            mine: c.expectedText,
            theirs: 'other@acme.internal',
          },
        ]}
        resolve={() => {}}
      />,
    );
    expect(isInsideMaskedElement(container.querySelector('dt')!, MaskMode.Masked)).toBe(false);
    return screen.getByText(c.expectedText);
  },

  'kickstart-conflict-structured': async (c) => {
    const session: KickstartSession = {
      id: 'ks-1',
      scope: KickstartScope.Full,
      revision: 1,
      openedAt: '2026-08-12T00:00:00Z',
      stops: [],
      connect: { offered: false, afterStop: null, prompt: null, skip: null },
      scan: {
        state: KickstartScanState.Done,
        phase: null,
        notice: null,
        done: 0,
        total: 0,
        error: null,
        lockedNodes: 0,
        droppedSelections: 0,
        droppedLabels: [],
      },
      village: { connected: false, url: null, userId: null },
      conflicts: [],
    };
    const { container } = render(
      <ConflictPane
        copy={kickstartCopy(KickstartScope.Full)}
        session={session}
        rows={[
          {
            field: 'sources.claude-code.paths',
            stop: 'sources',
            label: 'claude-code folders',
            mine: [c.expectedText],
            theirs: ['/Users/other/project'],
          },
        ]}
        resolve={() => {}}
      />,
    );
    expect(isInsideMaskedElement(container.querySelectorAll('dt')[1]!, MaskMode.Masked)).toBe(false);
    return screen.getByText((text) => text.includes(c.expectedText));
  },

  'session-detail-publish-dialog-panel': async (c) => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = new URL(String(input), 'http://localhost');
        if (url.pathname === LocalRoute.GetSettings.pattern) {
          return jsonResponse(loadSettingsResponse());
        }
        return jsonResponse({});
      }),
    );
    function PublishDialogHost() {
      const { dialog } = useTranscriptPublish({
        sessionId: 'sess-publish-mask-1',
        title: c.expectedText,
        turns: [],
        revision: '1',
        coverage: { loadedSegments: 1, totalSegments: 1 },
        loaded: true,
        moreItems: [],
        openOnArrival: true,
        onArrivalHandled: () => {},
      });
      return <>{dialog}</>;
    }
    render(
      <PublishProvider>
        <PublishDialogHost />
      </PublishProvider>,
    );
    const panel = await screen.findByRole('dialog');
    expect(within(panel).getByText((text) => text.includes(c.expectedText))).toBeInTheDocument();
    const scrim = document.querySelector('.dlg-overlay .scrim');
    expect(scrim).not.toBeNull();
    expect(isInsideMaskedElement(scrim!, MaskMode.Masked)).toBe(false);
    return panel;
  },
};

function makeGroupedPageResponse(params: {
  page: number;
  total: number;
  projectName: string;
  title: string;
  sessionId: string;
  nextItems?: unknown[];
}) {
  const item = {
    kind: 'transcript',
    transcript: {
      title: params.title,
      session: {
        id: params.sessionId,
        harness: Harness.Codex,
        startTime: '2026-08-12T00:00:00Z',
        durationMins: 2,
        turnCount: 3,
        totalTokens: 500,
        toolCallCount: 0,
        project: `/Users/alice/work/${params.projectName}`,
        projectHash: ALPHA_HASH,
      },
      matches: [],
    },
    helperGroups: [],
  };
  return {
    page: params.page,
    perPage: 25,
    total: params.total,
    nextItems: params.nextItems ?? [],
    revision: '0',
    ordinarySessionTotal: params.total,
    helperThreadTotal: 0,
    items: [item],
  };
}

function makeRootSyncRow(id: string, projectName: string, title = '') {
  return {
    sync: {
      id,
      harness: Harness.ClaudeCode,
      hostSlug: '',
      model: '',
      previouslyPushed: false,
      projectName: `/Users/alice/work/${projectName}`,
      projectHash: ALPHA_HASH,
      startTime: '2026-08-12T14:20:00.000Z',
      durationMs: BigInt(60_000),
      totalTokens: 1000,
      turnCount: 2,
      syncStatus: SyncStatus.New,
    },
    publication: { state: LocalPublicationState.Unpublished, autoPublish: false, outsideSelection: false, sessionId: id },
    childCount: 0,
    preview: title,
    title,
  };
}

function assertTableChromeNotMasked(container: HTMLElement): void {
  const tableShell = container.querySelector('.libt');
  expect(tableShell).not.toBeNull();
  expect(tableShell!.closest(`[${FEEDBACK_MASK_ATTRIBUTE}]`)).toBeNull();
  const table = container.querySelector('table.libt-table');
  expect(table).not.toBeNull();
  expect(table!.closest(`[${FEEDBACK_MASK_ATTRIBUTE}]`)).toBeNull();
  const headers = container.querySelectorAll('thead th');
  expect(headers.length).toBeGreaterThan(0);
  for (const th of headers) {
    expect(isInsideMaskedElement(th, MaskMode.Masked)).toBe(false);
  }
}

const DEDICATED_TESTS: Record<string, () => Promise<void>> = {
  'share-redaction-review-unmasked': async () => {
    const redactionCase = MOUNT_POINTS.find((c) => c.name === 'share-redaction-review')!;
    const el = await RENDERERS['share-redaction-review'](redactionCase);
    const codeBlock = el.closest('.rdx-code');
    expect(codeBlock).not.toBeNull();
    expect(isInsideMaskedElement(codeBlock!, MaskMode.Masked)).toBe(true);
    expect(isInsideMaskedElement(codeBlock!, MaskMode.Unmasked)).toBe(true);
  },

  'village.url': async () => {
    const secretUrl = 'https://village.secret.internal';
    const response = loadSettingsResponse();
    const villageUrlSetting = response.settings.find((s) => s.key === 'village.url')!;
    villageUrlSetting.value = secretUrl;
    villageUrlSetting.effective = secretUrl;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = new URL(String(input), 'http://localhost');
        if (url.pathname === LocalRoute.GetSyncAuth.pattern) return jsonResponse({ authenticated: false });
        return jsonResponse(response);
      }),
    );
    const { container } = render(<SettingsPageClient section="advanced" />);
    const valueEl = await screen.findByText(secretUrl);
    const row = container.querySelector('[data-setting-keys="village.url"]')!;
    expect(isInsideMaskedElement(row.querySelector('.srow-label')!, MaskMode.Masked)).toBe(false);
    assertMaskedWithCategory(valueEl, MaskCategory.SensitiveInputs);
  },

  'home-browse-channel-error': async () => {
    envState.channelFault = WebFault.topicError(FaultOperation.SessionsRead, ChannelTopic.Sessions, SERVER_SECRET);
    render(<LegacyHomeBrowse view="flat" />);
    const hidden = screen.getByText(SERVER_SECRET);
    assertMaskedWithCategory(hidden, MaskCategory.SensitiveInputs);
    expect(isInsideMaskedElement(hidden.parentElement!, MaskMode.Unmasked)).toBe(false);
  },

  'home-browse-discovery-error': async () => {
    vi.stubGlobal('fetch', vi.fn(async () => jsonResponse({ error: SERVER_SECRET }, 500)));
    render(<LegacyHomeBrowse view="projects" />);
    assertMaskedWithCategory(await screen.findByText((text) => text.includes(SERVER_SECRET)), MaskCategory.SensitiveInputs);
  },

  'connection-notice-server-part': async () => {
    const fault = WebFault.frameInvalid(FaultOperation.SessionsRead, SERVER_SECRET);
    envState.connectionFault = fault;
    render(<ConnectionFaultNotice />);
    const hidden = screen.getByText(SERVER_SECRET);
    assertMaskedWithCategory(hidden, MaskCategory.SensitiveInputs);
    // Peasant's own words around it stay readable, and the whole sentence is unchanged.
    expect(isInsideMaskedElement(hidden.parentElement!, MaskMode.Masked)).toBe(false);
    expect(hidden.parentElement!.textContent).toBe(fault.message);
  },

  'connection-notice-own-words-only': async () => {
    const fault = WebFault.payloadTooLarge(FaultOperation.SessionsRead, 9, 8);
    envState.connectionFault = fault;
    const { container } = render(<ConnectionFaultNotice />);
    expect(screen.getByRole('status').textContent).toContain(fault.message);
    expect(container.querySelector(`[${FEEDBACK_MASK_ATTRIBUTE}]`)).toBeNull();
  },

  'settings-refused-change': async () => {
    // fairtrade's row draws this reason itself, so a selector hides it.
    const refuse = async () => { throw new Error(SERVER_SECRET); };
    render(<SettingRow label="check for updates" control="switch" value={false} onCommit={refuse} />);
    fireEvent.click(screen.getByRole('switch'));
    const hidden = await screen.findByText((text) => text.includes(SERVER_SECRET));
    expect(isInsideMaskedElement(hidden, MaskMode.Masked)).toBe(true);
    expect(isInsideMaskedElement(hidden, MaskMode.Unmasked)).toBe(true);
  },

  'settings-ownership-error': async () => {
    render(<LocalOwnershipRow status={null} readError={SERVER_SECRET} onChanged={() => {}} />);
    const hidden = screen.getByRole('alert');
    expect(hidden.textContent).toBe(SERVER_SECRET);
    expect(isInsideMaskedElement(hidden, MaskMode.Unmasked)).toBe(true);
  },

  'settings-output-base-path': async () => {
    const secretBasePath = '/Users/alice/.local/share/peasant-secret';
    const response = loadSettingsResponse();
    const basePathSetting = response.settings.find((s) => s.key === 'output.basePath')!;
    basePathSetting.value = secretBasePath;
    basePathSetting.effective = secretBasePath;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = new URL(String(input), 'http://localhost');
        if (url.pathname === LocalRoute.GetSyncAuth.pattern) return jsonResponse({ authenticated: false });
        return jsonResponse(response);
      }),
    );
    const { container } = render(<SettingsPageClient section="advanced" />);
    const valueEl = await screen.findByText(secretBasePath);
    const row = container.querySelector('[data-setting-keys="output.basePath"]')!;
    expect(isInsideMaskedElement(row.querySelector('.srow-label')!, MaskMode.Masked)).toBe(false);
    assertMaskedWithCategory(valueEl, MaskCategory.SensitiveInputs);
  },

  'kickstart-session-preview': async () => {
    envState.previewLines = ['Streamed raw user prompt'];
    render(
      <SessionPreview
        sessionId="setup-1"
        nodeId="node-1"
        label="Raw preview title"
        scanGeneration={0}
      />,
    );
    const matches = await screen.findAllByText((text) => text.includes(envState.previewLines[0]));
    assertMaskedWithCategory(matches[matches.length - 1], MaskCategory.TranscriptContent);
  },

  'session-detail-trajectory-graph': async () => {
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
    // unstring-allow: copy-query-literal — the tab label is fairtrade's own and fairtrade exports no member for it
    await user.click(screen.getByRole('tab', { name: 'flow' }));
    const expectedTitle = strikeMountedWebFixture.sessionDetail.turns![0]!.content;
    const graphRoot = await waitFor(() => {
      const root = view.container.querySelector('.tb-graph');
      if (!root || !root.textContent?.includes(expectedTitle)) {
        throw new Error('graph node text not rendered');
      }
      return root;
    });
    assertMaskedWithCategory(graphRoot, MaskCategory.TranscriptContent);
  },

  'grouped-sessions-group-continues': async () => {
    const projectName = 'secret-grouped-continues-project';
    const nextItem = makeGroupedPageResponse({
      page: 2,
      total: 30,
      projectName,
      title: 'Next page grouped session',
      sessionId: 'grouped-next-1',
    }).items[0];
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        jsonResponse(
          makeGroupedPageResponse({
            page: 1,
            total: 30,
            projectName,
            title: 'Page 1 grouped session',
            sessionId: 'grouped-p1-1',
            nextItems: [nextItem],
          }),
        ),
      ),
    );
    const { container } = render(<GroupedSessionsSection variant="sessions" heading="grouped sessions" />);
    const continuesRow = await waitFor(() => {
      const el = container.querySelector('[data-row-kind="continues"]');
      if (!el) throw new Error('grouped continues row not rendered');
      return el;
    });
    expect(continuesRow.textContent).toContain(projectName);
    assertMaskedWithCategory(continuesRow, MaskCategory.TranscriptContent);
  },

  'grouped-sessions-group-continuation': async () => {
    const user = userEvent.setup();
    const projectName = 'secret-grouped-cont-project';
    const page1 = makeGroupedPageResponse({
      page: 1,
      total: 30,
      projectName,
      title: 'Page 1 grouped session',
      sessionId: 'grouped-cont-p1',
    });
    const page2 = makeGroupedPageResponse({
      page: 2,
      total: 30,
      projectName,
      title: 'Page 2 grouped session',
      sessionId: 'grouped-cont-p2',
    });
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = new URL(String(input), 'http://localhost');
        return jsonResponse(url.searchParams.get('page') === '2' ? page2 : page1);
      }),
    );
    const { container } = render(<GroupedSessionsSection variant="sessions" heading="grouped sessions" />);
    await waitFor(() => {
      if (!container.querySelector('[data-row-kind="group"]')) throw new Error('page 1 not rendered');
    });
    const pageButtons = container.querySelectorAll('.pgn-num');
    expect(pageButtons.length).toBeGreaterThanOrEqual(2);
    await user.click(pageButtons[1]!);
    const continuationRow = await waitFor(() => {
      const el = container.querySelector('[data-row-kind="continuation"]');
      if (!el) throw new Error('grouped continuation row not rendered');
      return el;
    });
    expect(continuationRow.textContent).toContain(projectName);
    assertMaskedWithCategory(continuationRow, MaskCategory.TranscriptContent);
  },

  'grouped-sessions-no-whole-table-mask': async () => {
    const projectName = 'secret-grouped-table-project';
    const sessionTitle = 'Grouped table session title';
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        jsonResponse(
          makeGroupedPageResponse({
            page: 1,
            total: 30,
            projectName,
            title: sessionTitle,
            sessionId: 'grouped-whole-1',
          }),
        ),
      ),
    );
    const { container } = render(<GroupedSessionsSection variant="sessions" heading="grouped sessions" />);
    const groupRow = await waitFor(() => {
      const el = container.querySelector('[data-row-kind="group"]');
      if (!el) throw new Error('grouped header row not rendered');
      return el;
    });
    assertTableChromeNotMasked(container);
    expect(isInsideMaskedElement(container.querySelector('.libt-footer')!, MaskMode.Masked)).toBe(false);
    const dataRow = container.querySelector('[data-row-kind="row"]') as HTMLElement;
    expect(dataRow).not.toBeNull();
    const cells = dataRow.querySelectorAll('td');
    expect(cells[2]?.textContent).toBe('codex');
    expect(isInsideMaskedElement(cells[2]!, MaskMode.Masked)).toBe(false);
    expect(isInsideMaskedElement(cells[3]!, MaskMode.Masked)).toBe(false);
    expect(isInsideMaskedElement(cells[4]!, MaskMode.Masked)).toBe(false);
    assertMaskedWithCategory(within(dataRow).getByText(sessionTitle), MaskCategory.TranscriptContent);
    assertMaskedWithCategory(within(dataRow).getByText(projectName), MaskCategory.TranscriptContent);
    assertMaskedWithCategory(groupRow, MaskCategory.TranscriptContent);
  },

  'home-root-session-group-continues': async () => {
    const projectName = 'secret-root-continues-project';
    const row = makeRootSyncRow('root-cont-1', projectName);
    const nextRow = makeRootSyncRow('root-cont-2', projectName);
    const { container } = render(
      <RootSessionList
        rows={[row]}
        titles={new Map([['root-cont-1', 'Root page 1 session']])}
        previews={new Map([['root-cont-1', 'Root page 1 session']])}
        home={{
          rootPage: { items: [row], nextItems: [nextRow], page: 1, perPage: PageSize.P25, total: 50, revision: '0' },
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
          total: 50,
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
          groupBy: HomeGroupBy.Project,
          visibleColumns: [HomeColumn.Session, HomeColumn.Project],
          collapsed: [],
        }}
        total={50}
        onViewStateChange={() => {}}
        onPageChange={() => {}}
        onPageSizeChange={() => {}}
      />,
    );
    const continuesRow = container.querySelector('[data-row-kind="continues"]');
    expect(continuesRow).not.toBeNull();
    expect(continuesRow!.textContent).toContain(projectName);
    assertMaskedWithCategory(continuesRow!, MaskCategory.TranscriptContent);
  },

  'home-root-session-group-continuation': async () => {
    const projectName = 'secret-root-continuation-project';
    const prevRow = makeRootSyncRow('root-prev-1', projectName);
    const row = makeRootSyncRow('root-curr-1', projectName);
    const { container } = render(
      <RootSessionList
        rows={[row]}
        titles={new Map([['root-curr-1', 'Root page 2 session']])}
        previews={new Map([['root-curr-1', 'Root page 2 session']])}
        home={{
          rootPage: { items: [row], nextItems: [], page: 2, perPage: PageSize.P25, total: 50, revision: '0' },
          previousPage: { items: [prevRow], nextItems: [], page: 1, perPage: PageSize.P25, total: 50, revision: '0' },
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
          total: 50,
          revision: '0',
          loadProjects: vi.fn(async () => {}),
          refresh: vi.fn(async () => {}),
          retry: vi.fn(),
          toggle: vi.fn(),
          more: vi.fn(),
          retryChild: vi.fn(),
        }}
        filter={LocalSyncPublicationFilter.All}
        page={2}
        pageSize={PageSize.P25}
        viewState={{
          groupBy: HomeGroupBy.Project,
          visibleColumns: [HomeColumn.Session, HomeColumn.Project],
          collapsed: [],
        }}
        total={50}
        onViewStateChange={() => {}}
        onPageChange={() => {}}
        onPageSizeChange={() => {}}
      />,
    );
    const continuationRow = container.querySelector('[data-row-kind="continuation"]');
    expect(continuationRow).not.toBeNull();
    expect(continuationRow!.textContent).toContain(projectName);
    assertMaskedWithCategory(continuationRow!, MaskCategory.TranscriptContent);
  },

  'home-root-session-no-whole-table-mask': async () => {
    const projectName = 'secret-root-table-project';
    const sessionTitle = 'Root table session title';
    const row = makeRootSyncRow('root-whole-1', projectName);
    const { container } = render(
      <RootSessionList
        rows={[row]}
        titles={new Map([['root-whole-1', sessionTitle]])}
        previews={new Map([['root-whole-1', sessionTitle]])}
        home={{
          rootPage: { items: [row], nextItems: [], page: 1, perPage: PageSize.P25, total: 50, revision: '0' },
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
          total: 50,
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
          groupBy: HomeGroupBy.Project,
          visibleColumns: [HomeColumn.Session, HomeColumn.Project, HomeColumn.Turns],
          collapsed: [],
        }}
        total={50}
        onViewStateChange={() => {}}
        onPageChange={() => {}}
        onPageSizeChange={() => {}}
      />,
    );
    assertTableChromeNotMasked(container);
    expect(isInsideMaskedElement(container.querySelector('.libt-footer')!, MaskMode.Masked)).toBe(false);
    const dataRow = container.querySelector('[data-row-kind="row"]') as HTMLElement;
    expect(dataRow).not.toBeNull();
    const cells = dataRow.querySelectorAll('td');
    expect(cells[1]?.textContent).toBe('2');
    expect(isInsideMaskedElement(cells[1]!, MaskMode.Masked)).toBe(false);
    assertMaskedWithCategory(within(dataRow).getByText(sessionTitle), MaskCategory.TranscriptContent);
    assertMaskedWithCategory(container.querySelector('[data-row-kind="group"]')!, MaskCategory.TranscriptContent);
  },
};

describe('feedback mask mount points', () => {
  beforeEach(() => {
    envState.searchParams = new URLSearchParams();
    envState.pathname = `/projects/${ALPHA_HASH}/sess-1`;
    envState.wsChannel = () => ({ sessions: [] });
    envState.channelFault = null;
    envState.connectionFault = null;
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
    const callCountsByFile = new Map<string, number>();
    for (const fullPath of collectSourceFiles(srcRoot)) {
      const rel = relative(process.cwd(), fullPath).replaceAll('\\', '/');
      if (rel === 'src/lib/feedback/masking.ts') continue;
      const matches = readFileSync(fullPath, 'utf8').match(/\b(?:conditionalFeedbackMaskProps|feedbackMaskProps)\(/g);
      if (!matches || matches.length === 0) continue;
      callCountsByFile.set(`src/${relative(srcRoot, fullPath).replaceAll('\\', '/')}`, matches.length);
    }

    const declaredCountsByFile = new Map<string, number>();
    for (const c of MOUNT_POINTS) {
      declaredCountsByFile.set(c.file, (declaredCountsByFile.get(c.file) ?? 0) + 1);
    }

    const allFiles = new Set([...callCountsByFile.keys(), ...declaredCountsByFile.keys()]);
    for (const file of [...allFiles].sort((a, b) => a.localeCompare(b))) {
      const callCount = callCountsByFile.get(file) ?? 0;
      const declaredCount = declaredCountsByFile.get(file) ?? 0;
      expect(
        declaredCount,
        `${file} has ${callCount} feedbackMaskProps( call site(s) but ${declaredCount} mount-point case(s)`,
      ).toBe(callCount);
    }

    const rendererNames = new Set(Object.keys(RENDERERS));
    for (const c of MOUNT_POINTS) {
      expect(rendererNames.has(c.name), `missing renderer for ${c.name}`).toBe(true);
    }

    expect([...Object.keys(DEDICATED_TESTS)].sort()).toEqual([...DEDICATED_REQUIRED_NAMES].sort());
  });

  it('lists every place that draws words of the server or the system', () => {
    // An element's child such as {error} or {scan.notice}, drawn as it is in an
    // element that does not hide itself.
    const bareErrorText = /(?<![=$(\w])(?<!<ServerText>|\.\.\.feedbackMaskProps\([\w.]+\)\}>)\{[\w.?!]*(?:message|[eE]rror|[fF]ailure|[rR]eason|[nN]otice)\}/g;
    const found = { marked: {} as Record<string, number>, bare: {} as Record<string, number> };
    const srcRoot = resolve(process.cwd(), 'src');
    for (const fullPath of collectSourceFiles(srcRoot)) {
      const file = `src/${relative(srcRoot, fullPath).replaceAll('\\', '/')}`;
      if (!file.endsWith('.tsx') || file.startsWith('src/app/dev/') || file === 'src/components/ServerText.tsx') continue;
      const source = readFileSync(fullPath, 'utf8');
      const marked = source.match(/<(?:ServerText|FaultText)\b/g)?.length ?? 0;
      const bare = source.match(bareErrorText)?.length ?? 0;
      if (marked > 0) found.marked[file] = marked;
      if (bare > 0) found.bare[file] = bare;
    }
    expect(found.marked).toEqual(Object.fromEntries(SERVER_TEXTS.map(({ file, texts }) => [file, texts.length])));
    expect(found.bare).toEqual(Object.fromEntries(BARE_ERROR_TEXTS.map(({ file, count }) => [file, count])));
  });

  it.each(MOUNT_POINTS)('$name ($file)', async (c) => {
    const el = await RENDERERS[c.name](c);
    assertMaskedWithCategory(el, c.category);
  });

  it.each(DEDICATED_REQUIRED_NAMES)('dedicated: %s', async (name) => {
    await DEDICATED_TESTS[name]();
  });
});
