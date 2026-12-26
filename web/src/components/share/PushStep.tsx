'use client';

import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { CheckCircle2, CircleAlert, Clock, ExternalLink, LoaderCircle, Globe, Info, LockKeyhole, Minus, RotateCcw, ShieldCheck, Zap } from 'lucide-react';
import Link from 'next/link';
import type { SyncPushResponse } from '@peasant-labs/schema';
import { Button, Checkbox, ProviderIcon } from '@/lib/ft-ui';
import { runPush } from '@/lib/share/push';
import { PublishingRequestError } from '@/lib/share/publishing';
import { pushHeadline, pushRowResult, readerLine, restLine, type PushRowResult } from '@/lib/share/pushSummary';
import { redactionCacheKey, unreadPartsOf, type RedactionCache } from '@/lib/share/redactionScan';
import { hiddenDetails } from '@/lib/share/hiddenDetails';
import { unreadPartsLine } from '@/lib/share/unreadParts';
import { sessionPreviewTitle } from '@/lib/share/sessionLabel';
import { SLOW_AFTER_MS, timeSoFar } from '@/lib/share/checkingStage';
import type { ShareSession } from '@/lib/share/types';
import { DEFAULT_REDACTION_LEVEL, type SelectableRedactionLevel } from '@/lib/share/redactions';
import { useVillageSignIn } from '@/lib/kickstart/useVillageSignIn';
import { collectiveNames, collectiveNote } from '@/components/session-detail/v2/publish/publishModel';
import { settingsSectionHref } from '@/lib/settings/catalog';
import { SETUP_COPY } from '@/lib/setup/copy';
import type { SetShareFooterActions } from '@/components/share/footer-actions';
import { useReaders, type ReadersRead } from '@/components/share/useReaders';
import { useWizardCollectives } from '@/components/share/useWizardCollectives';
import { usePublishJobs } from '@/contexts/PublishJobsContext';
import { conditionalFeedbackMaskProps, feedbackMaskProps } from '@/lib/feedback/masking';
import { MaskCategory } from '@/lib/feedback/types';
import ErrorCard from '@/components/ErrorCard';
import { ServerText } from '@/components/ServerText';

/** Peasant online, where transcripts are published to. */
function onlineUrl(): string {
  return process.env.NEXT_PUBLIC_COMMONS_URL ?? 'https://village.peasantlabs.org';
}

/** The words this step's controls carry. */
export const PushStepLabels = Object.freeze({
  Publish: 'publish',
  TryAgain: 'try again',
  ReadAgain: 'read again',
  LogIn: 'log in',
  StopWaiting: 'stop waiting',
  OpenOnline: 'open peasant online',
  Sessions: 'your sessions',
  SetUpAutomatic: 'set up automatic publishing',
  /** Who can read what is sent, before and after the push. */
  Readers: /^who can read/,
  Slow: /you can leave this page/,
} as const);

type Push =
  | { phase: 'idle' }
  /** `before`: the answer of the push that this one tries again. */
  | { phase: 'pushing'; startedAt: number; before: SyncPushResponse | null }
  | { phase: 'done'; response: SyncPushResponse }
  /** `refused`: the server turned the request away, so nothing was sent. */
  | { phase: 'error'; message: string; refused: boolean; before: SyncPushResponse | null };

/** The last answer peasant gave, also while a retry runs or after it failed. */
function lastAnswer(push: Push): SyncPushResponse | null {
  if ('response' in push) return push.response;
  return 'before' in push ? push.before : null;
}

const NO_COLLECTIVES: ReadonlySet<string> = new Set();

const plural = (count: number, one: string) => `${count.toLocaleString('en-US')} ${one}${count === 1 ? '' : 's'}`;

function usePush(sessionIds: string[], redactionLevel: SelectableRedactionLevel) {
  const [push, setPush] = useState<Push>({ phase: 'idle' });
  const running = useRef(false);
  const { watch } = usePublishJobs();

  // A new selection is a new push.
  useEffect(() => { setPush({ phase: 'idle' }); }, [sessionIds]);

  const start = useCallback(async (add: readonly string[]) => {
    if (running.current) return;
    running.current = true;
    setPush((previous) => ({ phase: 'pushing', startedAt: Date.now(), before: lastAnswer(previous) }));
    try {
      const push = runPush(sessionIds, redactionLevel, { add, remove: [] });
      watch(sessionIds, push);
      const response = await push;
      setPush({ phase: 'done', response });
    } catch (error: unknown) {
      setPush((previous) => ({
        phase: 'error',
        before: lastAnswer(previous),
        message: error instanceof Error ? error.message : String(error),
        refused: error instanceof PublishingRequestError && error.status >= 400 && error.status < 500,
      }));
    } finally {
      running.current = false;
    }
  }, [sessionIds, redactionLevel, watch]);

  return { push, start };
}

/** Milliseconds since `startedAt`, once a second; 0 while nothing runs. */
function useElapsed(startedAt: number | null): number {
  const [now, setNow] = useState(0);
  useEffect(() => {
    if (startedAt === null) return;
    setNow(Date.now());
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [startedAt]);
  return startedAt === null ? 0 : Math.max(0, now - startedAt);
}

const ROW_ICONS = {
  done: CheckCircle2,
  unchanged: Minus,
  held: Clock,
  error: CircleAlert,
} as const;

function SentRow({ session, hidden, result }: { session: ShareSession; hidden: number | undefined; result: PushRowResult | null }) {
  const Icon = result ? ROW_ICONS[result.state.wire] : null;
  return (
    <li className="share-send-row">
      <ProviderIcon harness={session.provider} accent />
      <div className="share-send-name">
        <span className="share-send-title" {...conditionalFeedbackMaskProps(MaskCategory.TranscriptContent, Boolean(session.preview?.trim()))}>{sessionPreviewTitle(session.preview, session.id)}</span>
        {result?.notes.map((note) => <p key={note} className="share-send-note" data-state={result.state.wire}>{note}</p>)}
      </div>
      {result && Icon
        ? <span className="share-send-state" data-state={result.state.wire}>
          <Icon aria-hidden="true" />{result.state.label}
          {result.url && <a href={result.url} target="_blank" rel="noopener noreferrer" aria-label={`open ${sessionPreviewTitle(session.preview, session.id)} on peasant online`}><ExternalLink aria-hidden="true" /></a>}
        </span>
        : hidden !== undefined && <span className="share-send-state tabular-nums">{hiddenDetails(hidden)}</span>}
    </li>
  );
}

interface PushStepProps {
  sessions: ShareSession[];
  selectedIds: Set<string>;
  /** Redaction level chosen on the Redact step, sent with the push. */
  redactionLevel?: SelectableRedactionLevel;
  /** The Redact step's scans, for how much each session has hidden. */
  cache?: RedactionCache;
  /** When true, the push is not run: mock sessions are not on this computer. */
  useMock?: boolean;
  onFooterActionsChange: SetShareFooterActions;
}

/**
 * The wizard's last step: what leaves this computer, and who can read it. No
 * collective is needed to publish; with none ticked a first publication is
 * private to its author, and an update keeps its readers.
 */
export function PushStep({
  sessions,
  selectedIds,
  redactionLevel = DEFAULT_REDACTION_LEVEL,
  cache,
  useMock = false,
  onFooterActionsChange,
}: PushStepProps) {
  const selected = useMemo(() => sessions.filter((session) => selectedIds.has(session.id)), [sessions, selectedIds]);
  const sessionIds = useMemo(() => selected.map((session) => session.id), [selected]);
  const updates = selected.filter((session) => session.shareStatus === 'updated').length;

  const { push, start } = usePush(sessionIds, redactionLevel);
  const startedAt = push.phase === 'pushing' ? push.startedAt : null;
  const answer = push.phase === 'done' ? push.response : null;
  const answered = lastAnswer(push);
  const stopped = push.phase === 'error' ? push : null;
  const elapsedMs = useElapsed(startedAt);
  const { read, retry } = useWizardCollectives(sessionIds[0], !useMock);
  const { waiting, slow, failure, signIn, cancel } = useVillageSignIn();
  const [ticked, setTicked] = useState<ReadonlySet<string>>(NO_COLLECTIVES);

  const collectives = useMemo(() => (read.status === 'ready' ? read.collectives : []), [read]);
  const names = useMemo(() => collectiveNames(collectives, null), [collectives]);
  const add = useMemo(() => collectives.map((collective) => collective.group.id).filter((id) => ticked.has(id)), [collectives, ticked]);
  const tick = (id: string, on: boolean) => setTicked((previous) => {
    const next = new Set(previous);
    if (on) next.add(id);
    else next.delete(id);
    return next;
  });

  const logIn = () => { void signIn().then((done) => { if (done) retry(); }); };

  const signedOut = read.status === 'signed-out';
  const reading = !useMock && read.status === 'loading';
  // Sending everything again is safe: a session that is already online is
  // skipped or updated, so only the failed ones are new work.
  const editable = startedAt === null && answer === null;
  const retryable = stopped !== null || (answer !== null && answer.errors > 0);
  useLayoutEffect(() => {
    const label = retryable ? PushStepLabels.TryAgain : add.length > 0 ? `publish to ${plural(add.length, 'collective')}` : PushStepLabels.Publish;
    onFooterActionsChange(editable || retryable
      ? { primary: {
          label,
          onClick: () => void start(add),
          disabled: useMock || signedOut || reading,
          title: useMock ? 'these are example sessions, so nothing can be published' : signedOut ? 'log in to peasant online first' : undefined,
        } }
      : null);
    return () => onFooterActionsChange(null);
  }, [add, editable, onFooterActionsChange, reading, retryable, signedOut, start, useMock]);

  const results = useMemo(
    () => answered && new Map(answered.sessions.map((session) => [session.sessionId, session])),
    [answered],
  );
  const leftOut = useMemo(() => unreadPartsLine(selected.flatMap((session) => {
    const unreadParts = unreadPartsOf(cache?.get(redactionCacheKey(redactionLevel, session.id)));
    return unreadParts === undefined ? [] : [unreadParts];
  })), [cache, redactionLevel, selected]);
  const readersRead = useReaders(sessionIds, answered);
  const members = useMemo(() => new Map(collectives.map(({ group }) => [group.id, group.member_count])), [collectives]);
  const url = onlineUrl();

  return (
    <div className="share-send">
      {startedAt !== null && (
        <div className="share-send-status">
          {/* The time is outside the live region, which would speak every second. */}
          <p role="status"><LoaderCircle className="animate-spin" aria-hidden="true" />publishing {plural(selected.length, 'session')}…</p>
          {elapsedMs >= SLOW_AFTER_MS && <p className="share-send-note"><span className="tabular-nums">{timeSoFar(elapsedMs)}.</span> long sessions take longer to send. you can leave this page, it keeps going.</p>}
        </div>
      )}
      {answer && (
        <div className="share-send-status" role="status">
          <h2>{pushHeadline(answer, selected.length)}</h2>
          <Button as="a" size="sm" variant="secondary" href={url} target="_blank" rel="noopener noreferrer" iconRight={ExternalLink}>{PushStepLabels.OpenOnline}</Button>
        </div>
      )}
      {stopped && (
        <ErrorCard>
          {/* No answer is not proof that nothing left: a push that lost its
              connection may have sent some sessions already. */}
          <p className="share-send-title">{stopped.refused ? (stopped.before ? 'nothing more was sent.' : 'nothing was sent.') : 'publishing stopped before peasant said what was sent.'}</p>
          <p className="share-send-note"><ServerText>{stopped.message}</ServerText></p>
          {!stopped.refused && <p className="share-send-note">some sessions may be online already. trying again updates those and sends the rest.</p>}
        </ErrorCard>
      )}

      <section className="share-send-what" aria-labelledby="share-send-what">
        <h2 id="share-send-what">{results ? PushStepLabels.Sessions : 'what leaves this computer'}</h2>
        <ul>
          {selected.map((session) => {
            const scan = cache?.get(redactionCacheKey(redactionLevel, session.id));
            const hidden = scan?.status === 'success' ? scan.matchCount ?? scan.redactions.length : undefined;
            return <SentRow key={session.id} session={session} hidden={hidden} result={results ? pushRowResult(results.get(session.id), names) : null} />;
          })}
        </ul>
        {!results && <>
        {leftOut && <p className="share-send-fact"><Info aria-hidden="true" /><span>{leftOut}</span></p>}
        <p className="share-send-fact"><ShieldCheck aria-hidden="true" /><span>redacted here first, at the {redactionLevel} level, which hides what its patterns match. the originals stay on this computer.</span></p>
        <p className="share-send-fact"><ExternalLink aria-hidden="true" /><span>annotations and commit links go with each session, to <a href={url} target="_blank" rel="noopener noreferrer">peasant online</a>.</span></p>
        </>}
      </section>

      {answered && <ReadersNow read={readersRead} total={selected.length} members={members} />}
      {answer && answer.new + answer.updated > 0 && (
        <p className="share-send-fact">
          <Zap aria-hidden="true" />
          <span>new sessions can be sent when you git push, with secrets hidden. <Link href={settingsSectionHref('automatic-publishing')} className="docs-link-inline">{PushStepLabels.SetUpAutomatic}</Link></span>
        </p>
      )}
      {!answered && <section className="share-send-who" aria-labelledby="share-send-who">
        <h2 id="share-send-who">who can read {selected.length === 1 ? 'it' : 'them'}</h2>
        {useMock && <p className="share-send-fact">these are example sessions, so nothing can be published.</p>}
        {reading && <p className="share-send-fact" role="status"><LoaderCircle className="animate-spin" aria-hidden="true" />reading your collectives…</p>}
        {signedOut && (
          <div className="share-send-login">
            <p>log in to peasant online to share your sessions with others.</p>
            <Button variant="primary" onClick={logIn} disabled={waiting}>{waiting ? 'waiting for your browser…' : PushStepLabels.LogIn}</Button>
            {waiting && <Button variant="ghost" onClick={cancel}>{PushStepLabels.StopWaiting}</Button>}
            {slow && <p className="share-send-note" role="status">{SETUP_COPY.logInSlow}</p>}
            {failure && <p className="share-send-note" data-state="error" role="alert"><ServerText>{failure}</ServerText></p>}
          </div>
        )}
        {read.status === 'error' && (
          <div className="share-send-login" role="alert">
            <p>couldn’t read your collectives. you can still publish, and share later.</p>
            <p className="share-send-note"><ServerText>{read.message}</ServerText></p>
            <Button size="sm" variant="secondary" icon={RotateCcw} onClick={retry}>{PushStepLabels.TryAgain}</Button>
          </div>
        )}
        {collectives.length > 0 && (
          <ul>
            {collectives.map((collective) => {
              const { id, name, member_count: members } = collective.group;
              const note = collectiveNote(collective);
              return (
                <li key={id}>
                  <label className="share-send-row">
                    <Checkbox checked={ticked.has(id)} disabled={!editable} onChange={(on) => tick(id, on)} aria-label={name} />
                    <CollectiveName name={name} note={note} />
                    <span className="share-send-state tabular-nums">{plural(members, 'member')}</span>
                  </label>
                </li>
              );
            })}
          </ul>
        )}
        {(read.status === 'ready' || read.status === 'error') && (
          <p className="share-send-fact">
            <LockKeyhole aria-hidden="true" />
            <span>{audienceLine({ total: selected.length, updates, ticked: add.length, listed: collectives.length })}</span>
          </p>
        )}
      </section>}
    </div>
  );
}

function CollectiveName({ name, note }: { name: string; note?: string | null }) {
  return (
    <span className="share-send-name">
      <span className="share-send-title" {...feedbackMaskProps(MaskCategory.TranscriptContent)}>{name}</span>
      {note && <span className="share-send-note">{note}</span>}
    </span>
  );
}

/** Who can read the sessions once a push answered. With none of them online, there is nothing to read. */
function ReadersNow({ read: { readers, error, retry }, total, members }: {
  read: ReadersRead;
  total: number;
  /** How many members each of the account's collectives has. */
  members: ReadonlyMap<string, number>;
}) {
  if (readers?.published === 0) return null;
  const them = total === 1 ? 'it' : 'them';
  const rest = readers && restLine(readers, total);
  return (
    <section className="share-send-who" aria-labelledby="share-send-who">
      <h2 id="share-send-who">who can read {them}</h2>
      {error !== null && (
        <div className="share-send-login" role="alert">
          <p>couldn’t read who can read {them}. open peasant online to see.</p>
          <p className="share-send-note"><ServerText>{error}</ServerText></p>
          <Button size="sm" variant="secondary" icon={RotateCcw} onClick={retry}>{PushStepLabels.ReadAgain}</Button>
        </div>
      )}
      {readers === null && error === null && <p className="share-send-fact" role="status"><LoaderCircle className="animate-spin" aria-hidden="true" />asking peasant online…</p>}
      {readers !== null && readers.collectives.length > 0 && (
        <ul>
          {readers.collectives.map((reader) => {
            const count = members.get(reader.id);
            return (
              <li key={reader.id} className="share-send-row">
                <CollectiveName name={reader.name} note={readerLine(reader, readers.published)} />
                {count !== undefined && <span className="share-send-state tabular-nums">{plural(count, 'member')}</span>}
              </li>
            );
          })}
        </ul>
      )}
      {rest !== null && (
        <p className="share-send-fact">
          {readers !== null && readers.open > 0 ? <Globe aria-hidden="true" /> : <LockKeyhole aria-hidden="true" />}
          <span>{rest}</span>
        </p>
      )}
    </section>
  );
}

/** Who reads the sessions with the collectives as they are ticked now. */
function audienceLine({ total, updates, ticked, listed }: { total: number; updates: number; ticked: number; listed: number }): string {
  const them = total === 1 ? 'it' : 'them';
  if (updates === total) return ticked > 0 ? `${total === 1 ? 'its' : 'their'} current readers stay too.` : `who can read ${them} now stays the same.`;
  const kept = updates > 0 ? ' an update keeps its readers.' : '';
  if (ticked > 0) return `you and the collectives you ticked can read ${them}.${kept}`;
  return listed > 0 ? `with none ticked, only you can read ${updates > 0 ? 'the new ones' : them}.${kept}` : `only you can read ${updates > 0 ? 'the new ones' : them} until you add a collective.${kept}`;
}
