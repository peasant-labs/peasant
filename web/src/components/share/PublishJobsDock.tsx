'use client';

import { usePublishJobs } from '@/contexts/PublishJobsContext';
import { feedbackMaskProps } from '@/lib/feedback/masking';
import { MaskCategory } from '@/lib/feedback/types';
import { PublishJobs, PublishJobState } from '@/lib/ft-ui';
import './publishJobsDock.css';

/** True because the peasant server sends the transcript, not this tab. */
const KEEPS_GOING = 'you can close this tab. it keeps going while peasant runs.';

/** The publishes that outlive the popup or page they were started from, in the corner of every page. */
export function PublishJobsDock() {
  const { jobs, cancel, dismiss } = usePublishJobs();
  if (jobs.length === 0) return null;
  const active = jobs.some((job) => job.state === PublishJobState.Active);
  return (
    <div className="publish-jobs-dock" {...feedbackMaskProps(MaskCategory.TranscriptContent)}>
      <PublishJobs jobs={jobs} onCancel={cancel} onDismiss={dismiss} note={active ? KEEPS_GOING : undefined} />
    </div>
  );
}
