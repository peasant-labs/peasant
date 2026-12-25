'use client';

import { Button } from '@/lib/ft-ui';
import { useFeedbackControl } from './FeedbackProvider';

/**
 * The way from a page that failed to the feedback panel, which adds the page and
 * the version. Nothing is drawn where there is no panel to open.
 */
export function ReportProblem() {
  const feedback = useFeedbackControl();
  if (feedback === null) return null;
  return (
    <Button
      variant="secondary"
      onClick={() => {
        if (!feedback.open) feedback.toggle();
      }}
    >
      report this problem
    </Button>
  );
}
