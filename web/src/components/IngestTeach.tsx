import Link from 'next/link';
import { HardDrive } from 'lucide-react';
import { EmptyState } from '@/lib/ft-ui';
import { DocsLink } from '@/components/DocsLink';
import { SELECTION_ROUTE } from '@/lib/kickstart/entry';

export const IngestTeachLabels = Object.freeze({ Index: 'index your sessions' } as const);

/**
 * The ONE "nothing indexed yet" empty state, shared by every surface that can
 * be empty because nothing has been indexed: the Home project view, the Map
 * picker, a project's session list. Its main action opens the page where
 * sessions are chosen and indexed, the same page the metrics and publish pages
 * send an empty computer to. How indexing works lives in the docs.
 */
export function IngestTeach({ headline = 'no sessions indexed yet' }: { headline?: string }) {
  return (
    <EmptyState
      icon={HardDrive}
      title={headline}
      action={(
        <div className="flex flex-wrap items-center justify-center gap-3">
          <Link className="btn btn-primary" href={SELECTION_ROUTE}>{IngestTeachLabels.Index}</Link>
          <DocsLink topic="record" size="md">how indexing works</DocsLink>
        </div>
      )}
    />
  );
}
