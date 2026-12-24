'use client';

import { CircleHelp } from 'lucide-react';
import { Button, Tooltip } from '@/lib/ft-ui';
import { cn } from '@/lib/utils';

/**
 * Shared help for every Peasant-owned surface that displays the session outcome.
 * The payload carries only the computed label, so this explains the rule
 * (computeOutcome in internal/metrics) and doesn't name a reason for one session.
 * The rule reads messages, not tool results: a session full of failed tool calls
 * can be "resolved", and the help says so. The rail that holds this cuts off a
 * tall tooltip, so keep it to a few lines.
 */
export function OutcomeHeuristicHelp({ className }: { className?: string }) {
  return (
    <span className={cn('inline-flex', className)}>
      <Tooltip
        content={(
          <span className="block text-left">
            <span className="block">
              an estimate from errors on messages. failed tool calls count only for cursor.
            </span>
            <span className="mt-1 block">
              <strong>resolved:</strong> almost none.
            </span>
            <span className="block">
              <strong>partial:</strong> some, or the last message.
            </span>
            <span className="block">
              <strong>failed:</strong> many, or most of the last ones.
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
