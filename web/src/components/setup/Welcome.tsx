import { SETUP_COPY } from '@/lib/setup/copy';
import { PrimaryAction, SetupShell, type SetupAction } from './SetupShell';
import { SetupPicture } from './SetupPicture';

/** The page before the first step: what setup is, what it promises, and one way on. */
export function Welcome({ onStart, onExit }: { onStart: () => void; onExit: () => void }) {
  const start: SetupAction = { label: 'start setup', run: onStart };
  return (
    <SetupShell title="setup" onExit={onExit} primary={start}>
      <div className="setup-hero">
        <div className="setup-hero-text">
          <h2 className="setup-h-hero">{SETUP_COPY.welcomeTitle}</h2>
          <p className="setup-lede">{SETUP_COPY.welcomeLead}</p>
          <p className="setup-line">{SETUP_COPY.welcomeLocal}</p>
          <PrimaryAction action={start} />
        </div>
        <SetupPicture picture="welcome" />
      </div>
    </SetupShell>
  );
}
