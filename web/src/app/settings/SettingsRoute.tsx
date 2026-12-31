'use client';

import { useSearchParams } from 'next/navigation';
import { useCallback } from 'react';
import { usePublishState } from '@/contexts/PublishContext';
import SettingsPageClient from './SettingsPageClient';

/** The settings page on the section its link names. */
export function SettingsRoute() {
  const searchParams = useSearchParams();
  const { updateRedactionCache } = usePublishState();
  // A review made before the change says what the old settings would publish.
  const forgetReviews = useCallback(() => updateRedactionCache(() => new Map()), [updateRedactionCache]);
  return <SettingsPageClient section={searchParams?.get('section')} onReviewStale={forgetReviews} />;
}
