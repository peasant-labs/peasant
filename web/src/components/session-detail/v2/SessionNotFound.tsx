'use client';

import Link from 'next/link';
import { FileX } from 'lucide-react';
import { EmptyState } from '@/lib/ft-ui';
import { Breadcrumbs } from '@/components/Breadcrumbs';
import { sessionsHref, type ProjectHash } from '@/lib/navigation/projectRoutes';
import type { CrumbItem } from './lib/scopeTurns';

/** What a session address shows when this computer has no such session. */
export function SessionNotFound({ projectHash, crumbs }: { projectHash: ProjectHash; crumbs: CrumbItem[] }) {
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
            <Link href={sessionsHref(projectHash)} className="btn btn-sm btn-primary">see this project’s sessions</Link>
            <Link href="/" className="btn btn-sm btn-secondary">go to home</Link>
          </div>
        )}
      />
    </div>
  );
}
