import { describe, expect, it } from 'vitest';
import { artifactIdentityCases } from '@/test/fixtures/localOwner';
import { formatAdapterVersion, formatArtifactIdentity } from './artifactIdentity';

describe('formatArtifactIdentity', () => {
  for (const testCase of artifactIdentityCases) {
    it(testCase.name, () => {
      expect(formatArtifactIdentity('owner', testCase.identity)).toBe(testCase.ownerText);
      expect(formatArtifactIdentity('author', testCase.identity)).toBe(
        testCase.ownerText.replace(/^owner/, 'author'),
      );
    });
  }

  it('renders nothing when the server did not project an identity', () => {
    expect(formatArtifactIdentity('owner', undefined)).toBeNull();
    expect(formatArtifactIdentity('owner', null)).toBeNull();
    expect(formatArtifactIdentity('author', undefined)).toBeNull();
  });
});

describe('formatAdapterVersion', () => {
  it('names the producer adapter version', () => {
    expect(formatAdapterVersion(3)).toBe('producer adapter v3');
  });

  it('renders nothing when no version was projected', () => {
    expect(formatAdapterVersion(undefined)).toBeNull();
    expect(formatAdapterVersion(null)).toBeNull();
  });
});
