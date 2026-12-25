import { afterEach, beforeEach, describe, it, vi } from 'vitest';
import { loadCases } from '@/test/fixtures/kickstart';
import { freshVillageAuthReader } from '@/test/freshVillageAuth';
import { playCase, teardown } from '@/test/kickstartHarness';
import VillagePageClient from './VillagePageClient';

const CASES = 'src/app/village/testdata/village_page.yaml';

/** The online page on its mounted component, with the HTTP boundary scripted from the fixture. */
describe('the online page', () => {
  beforeEach(freshVillageAuthReader);
  afterEach(() => {
    vi.restoreAllMocks();
    teardown();
  });
  for (const entry of loadCases(CASES)) {
    it(entry.name, () => playCase(entry, <VillagePageClient />));
  }
});
