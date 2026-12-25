'use client';

import Link from 'next/link';
import { Unlink } from 'lucide-react';
import { EmptyState } from '@/lib/ft-ui';

export const BrokenLinkLabels = Object.freeze({
  Title: 'this link is broken',
  OpenSession: 'open the session from the start',
} as const);

/**
 * The page for a link whose address names a real place but whose details cannot
 * be read, a mistyped turn for instance. It says so and opens the place without
 * them, so the reader is never left at a dead end.
 */
export function BrokenLinkState({ message, action, href }: { message: string; action: string; href: string }) {
  return (
    <div className="asb-page animate-fade-up" role="alert">
      <EmptyState
        as="h1"
        icon={Unlink}
        title={BrokenLinkLabels.Title}
        message={message}
        action={<Link href={href} className="btn btn-primary">{action}</Link>}
      />
    </div>
  );
}
