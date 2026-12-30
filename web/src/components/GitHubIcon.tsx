import { BrandMark } from '@peasant-labs/fairtrade/ui';

/** GitHub's mark in a button's icon slot, beside words that name GitHub. */
export function GitHubIcon({ size }: { size?: number }) {
  return <BrandMark name="github" size={size} />;
}
