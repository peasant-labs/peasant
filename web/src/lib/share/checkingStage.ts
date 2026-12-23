/**
 * What the publish popup says while it checks a session, before anything can
 * leave this computer: the step running now and, once a step is slow, how long
 * it has run and what is slow. The time left is said only when it was measured.
 */
export type CheckingStep = 'preparing' | 'reindexing' | 'scanning' | 'reading';

export interface CheckingStage {
  /** The step running now, in one line. */
  stage: string;
  /** Once the step has run for SLOW_AFTER_MS: the time so far, and the time left when it was measured. */
  time?: string;
  /** With `time`: what is slow. */
  note?: string;
}

/** How long one step runs before the popup says what is slow. */
export const SLOW_AFTER_MS = 10_000;

const STAGES: Record<CheckingStep, { stage: (turns: number) => string; slow: string }> = {
  preparing: {
    stage: () => 'checking for secrets and personal details before anything leaves your computer',
    slow: 'this session is still loading on this computer.',
  },
  reindexing: {
    stage: () => 'updating this session’s index',
    slow: 'peasant is reading this session again, on this computer. publish waits for it.',
  },
  scanning: {
    // A page that has not received the session's turns has no count to name.
    stage: (turns) => (turns > 0 ? `checking ${turns} ${turns === 1 ? 'turn' : 'turns'} for secrets and personal details` : 'checking for secrets and personal details'),
    slow: 'a long session takes a few minutes. keep this tab open, it won’t time out.',
  },
  reading: {
    stage: () => 'reading who can read it online',
    slow: 'peasant online is slow to answer.',
  },
};

/** How long a step has run, in whole units: `45s`, `4 min`, `1h 5m`. */
export function timeSoFar(elapsedMs: number): string {
  const seconds = Math.floor(elapsedMs / 1000);
  if (seconds < 60) return `${seconds}s so far`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes} min so far`;
  return `${Math.floor(minutes / 60)}h ${minutes % 60}m so far`;
}

/** Before this much time and progress, a rate says nothing about the end. */
const MEASURED_AFTER_MS = 3_000;

/** The time left at the rate measured so far, or undefined while it cannot be said. */
export function timeLeft({ from, done, total, elapsedMs }: { from: number; done: number; total: number; elapsedMs: number }): string | undefined {
  if (elapsedMs < MEASURED_AFTER_MS || done <= from || done >= total) return undefined;
  const seconds = ((total - done) * elapsedMs) / (done - from) / 1000;
  if (seconds < 10) return 'a few seconds left';
  if (seconds < 60) return 'less than a minute left';
  if (seconds < 3600) return `about ${Math.round(seconds / 60)} min left`;
  return `about ${Math.round(seconds / 3600)}h left`;
}

export function checkingStage(step: CheckingStep, { turns, elapsedMs, left }: { turns: number; elapsedMs: number; left?: string }): CheckingStage {
  const { stage, slow } = STAGES[step];
  if (elapsedMs < SLOW_AFTER_MS) return { stage: stage(turns) };
  return { stage: stage(turns), time: left ? `${timeSoFar(elapsedMs)}, ${left}` : timeSoFar(elapsedMs), note: slow };
}
