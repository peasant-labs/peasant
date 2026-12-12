import { LocalArtifactIdentityKind } from '@peasant-labs/schema';
import { describe, expect, it } from 'vitest';
import { artifactIdentityCases } from '@/test/fixtures/localOwner';
import { ArtifactIdentityRole, formatAdapterVersion, formatArtifactIdentity } from './artifactIdentity';

describe('formatArtifactIdentity', () => {
  for (const testCase of artifactIdentityCases) {
    it(testCase.name, () => {
      expect(formatArtifactIdentity(ArtifactIdentityRole.Owner, testCase.identity)).toBe(testCase.ownerText);
      expect(formatArtifactIdentity(ArtifactIdentityRole.Author, testCase.identity)).toBe(
        testCase.ownerText.replace(/^owner/, 'author'),
      );
    });
  }

  it('fixture case names cover exactly the schema kind values', () => {
    const covered = new Set(artifactIdentityCases.map((testCase) => testCase.name.split('-')[0]));
    expect([...covered].sort()).toEqual(Object.values(LocalArtifactIdentityKind).sort());
  });

  it('renders nothing when the server did not project an identity', () => {
    expect(formatArtifactIdentity(ArtifactIdentityRole.Owner, undefined)).toBeNull();
    expect(formatArtifactIdentity(ArtifactIdentityRole.Owner, null)).toBeNull();
    expect(formatArtifactIdentity(ArtifactIdentityRole.Author, undefined)).toBeNull();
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
