'use client';

import { CircleHelp } from 'lucide-react';
import { Button, Tooltip } from '@/lib/ft-ui';
import { cn } from '@/lib/utils';

/**
 * Shared help for every Peasant-owned surface that displays the session outcome.
 * The payload carries only the computed label, so this explains the rule
 * (computeOutcome in internal/metrics) and doesn't name a reason for one session.
 * The rule reads messages, not tool results: a session full of failed tool calls
 * can be "resolved", and the help says so.
 */
export function OutcomeHeuristicHelp({ className }: { className?: string }) {
  return (
    <span className={cn('inline-flex', className)}>
      <Tooltip
        content={(
          <span className="block text-left">
            <span className="block">
              estimated from the errors recorded on messages, not a verified result. for most harnesses a failed tool call does not count.
            </span>
            <span className="mt-1 block">
              <strong>resolved:</strong> almost no message has an error.
            </span>
            <span className="block">
              <strong>partial:</strong> some messages have an error, or the last one does.
            </span>
            <span className="block">
              <strong>failed:</strong> many messages have an error, or most of the last ones do.
            </span>
            <span className="mt-1 block">
              the data holds the outcome, not the reason for it.
            </span>
          </span>
        )}
      >
        <Button
          type="button"
          variant="ghost"
          size="sm"
          icon={CircleHelp}
          aria-label="how session outcomes are estimated"
        >
          outcome help
        </Button>
      </Tooltip>
    </span>
  );
}
