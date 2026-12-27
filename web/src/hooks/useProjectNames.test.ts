import { renderHook } from '@testing-library/react';
import { expect, it } from 'vitest';
import { useProjectNames } from './useProjectNames';

it('never gives a later page the name an earlier page used for another project', () => {
  const [wren, hale] = ['github.com:wren/orchard', 'github.com:hale/orchard'];
  const of = (project: string) => [[project, project]] as const;
  const { result, rerender } = renderHook(({ projects }) => useProjectNames(projects), { initialProps: { projects: of(wren) } });
  expect(result.current(wren)).toBe('orchard');
  const first = result.current;
  rerender({ projects: of(wren) });
  expect(result.current).toBe(first);
  rerender({ projects: of(hale) });
  expect([wren, hale].map(result.current)).toEqual(['wren/orchard', 'hale/orchard']);
});
