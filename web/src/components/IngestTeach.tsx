import { HardDrive } from 'lucide-react';
import { EmptyState } from '@/lib/ft-ui';
import { DocsLink } from '@/components/DocsLink';

/**
 * The ONE "nothing indexed yet" empty state, shared by every surface that can
 * be empty because nothing has been indexed: the Home project view, the Map
 * picker, a project's session list. How indexing works lives in the docs,
 * so the state names what is missing and links there.
 */
export function IngestTeach({ headline = 'no sessions indexed yet' }: { headline?: string }) {
  return (
    <EmptyState
      icon={HardDrive}
      title={headline}
      action={<DocsLink topic="record">how indexing works</DocsLink>}
    />
  );
}
