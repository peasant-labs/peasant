import { describe, expect, it } from 'vitest';
import { clientFailuresSource, loadClientFailures } from './scan-refusals';

describe('client failure fixture loader', () => {
  it('loads the fixture as checked in', () => {
    expect(() => loadClientFailures(clientFailuresSource)).not.toThrow();
  });

  it('refuses a case that names no way the failure arrives', () => {
    const noWay = clientFailuresSource.replace('    unreachable: true\n', '');
    expect(noWay).not.toBe(clientFailuresSource);
    expect(() => loadClientFailures(noWay)).toThrow(/app-stopped-answering names 0 ways/);
  });

  it('refuses a case that names two ways the failure arrives', () => {
    const twoWays = clientFailuresSource.replace('    unreachable: true\n', '    unreachable: true\n    timedOutMs: 1000\n');
    expect(twoWays).not.toBe(clientFailuresSource);
    expect(() => loadClientFailures(twoWays)).toThrow(/app-stopped-answering names 2 ways/);
  });
});
