import { AnalyticsPageClient } from '../AnalyticsPageClient';

// Only the base /analytics/ path is pre-rendered. /analytics/{projectHash} is
// read on the client from the path, with the Go SPA handler serving
// analytics/index.html for it.
export function generateStaticParams() {
  return [{ segments: [] }];
}

export default function AnalyticsPage() {
  return <AnalyticsPageClient />;
}
