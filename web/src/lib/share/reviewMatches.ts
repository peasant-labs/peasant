import { isRedactionCategory, redactionCategoryFromLabel, type RedactionCategory } from '@peasant-labs/schema';
import { otherScanFailure, type ScanFailure } from '@/lib/share/scanFailure';
import type { Redaction } from '@/types/messages';

export interface ReviewMatch {
  id: string;
  category: RedactionCategory;
  confidence: number;
  before: string;
  after: string;
  kept: boolean;
}

export function reviewMatches(sessionId: string, redactions: readonly Redaction[]): ReviewMatch[] {
  return redactions.map((redaction) => ({
    id: `${sessionId}::${redaction.id}`,
    category: redactionCategoryFromLabel(redaction.category),
    confidence: redaction.confidence / 100,
    before: redaction.originalText,
    after: redaction.redactedReplacement,
    kept: false,
  }));
}

/**
 * Conversion failure belongs to owner readiness, not an exception from render.
 * It is parsed here, where it enters the app, into the scan failure the popup
 * and the wizard both show, worded by its member like any other.
 */
export function guardReviewMatches(adapt: () => ReviewMatch[]): { matches: ReviewMatch[]; failure: ScanFailure | null } {
  try {
    const matches = adapt();
    if (!matches.every((match) => isRedactionCategory(match.category))) throw new TypeError('unsupported review category');
    return { matches, failure: null };
  } catch {
    return { matches: [], failure: otherScanFailure('redaction review could not classify the scan while preparing publication; sharing remains blocked. Update the review packages and re-scan.') };
  }
}
