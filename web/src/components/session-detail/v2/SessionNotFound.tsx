'use client';

import Link from 'next/link';
import { FileX } from 'lucide-react';
import { EmptyState } from '@/lib/ft-ui';
import { Breadcrumbs } from '@/components/Breadcrumbs';
import { sessionsHref, type ProjectHash } from '@/lib/navigation/projectRoutes';
import type { CrumbItem } from './lib/scopeTurns';

export const SessionNotFoundLabels = Object.freeze({ Home: 'go to home' } as const);

/** What a session address shows when this computer has no such session. Without a project hash it leads home only. */
export function SessionNotFound({ projectHash, crumbs }: { projectHash: ProjectHash | null; crumbs: CrumbItem[] }) {
  return (
    <div className="asb-page" role="alert">
      <Breadcrumbs items={crumbs} />
      <EmptyState
        as="h1"
        icon={FileX}
        title="session not found"
        message="peasant has no session at this link on this computer. the link may be old, or the session was removed."
        action={(
          <div className="project-problem-actions">
            {projectHash && <Link href={sessionsHref(projectHash)} className="btn btn-sm btn-primary">see this project’s sessions</Link>}
            <Link href="/" className={`btn btn-sm ${projectHash ? 'btn-secondary' : 'btn-primary'}`}>{SessionNotFoundLabels.Home}</Link>
          </div>
        )}
      />
    </div>
  );
}
