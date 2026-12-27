import { afterEach, describe, expect, it } from 'vitest';
import { cleanup, render, screen, within } from '@testing-library/react';
import { isInsideMaskedElement } from '@/lib/feedback/masking';
import { MaskMode } from '@/lib/feedback/types';
import { ProjectPicker, rowsFromSummaries } from './ProjectPicker';
import {
  localReviewClarityFixture,
  makeClarityProjectSummaries,
} from '@/test/fixtures/localReviewClarity';

describe('ProjectPicker review clarity', () => {
  afterEach(() => cleanup());

  for (const testCase of localReviewClarityFixture.pickerCases) {
    it(testCase.name, () => {
      const projects = makeClarityProjectSummaries(testCase);
      const list = (query: string) => <ProjectPicker rows={rowsFromSummaries({ projects })} destination={testCase.destination} query={query} />;
      const { rerender } = render(list(''));

      expect(screen.getByRole('columnheader', { name: localReviewClarityFixture.copy.coverageVisibleLabel })).toBeInTheDocument();
      expect(screen.queryByRole('status')).not.toBeInTheDocument();

      const target = screen.getByRole('link', { name: testCase.expectedLinkName });
      expect(target).toHaveAttribute('href', testCase.expectedHref);
      expect(target).toHaveAccessibleDescription(testCase.expectedCoverageLabel);
      const row = target.closest('tr') as HTMLElement;
      // The figure's cell reads as a sentence and needs no hover.
      expect(within(row).getByRole('cell', { name: new RegExp(`^${testCase.expectedCoverageLabel}`) })).toHaveTextContent(`${testCase.recordedFiles} of ${testCase.totalFiles}`);
      // A name taken from a folder shows the folder under it.
      expect(within(row).getByTitle(testCase.targetProject)).toHaveTextContent(testCase.targetProject);

      rerender(list(testCase.searchQuery));
      expect(screen.getAllByRole('link')).toEqual([target]);
      expect(screen.getByRole('status')).toHaveTextContent(`1 project of ${testCase.projectCount}`);
      rerender(list('no matching project'));
      expect(screen.getByText('no projects match “no matching project”.')).toBeInTheDocument();
    });
  }

  it('tells two projects with one folder name apart, by name and by link', () => {
    const [first, second] = ['a', 'b'].map((digit) => digit.repeat(64));
    const row = { sessions: 1, recordedFiles: null, totalFiles: null, lastWorkMs: null, openChanges: null };
    render(<ProjectPicker destination="map" rows={[{ ...row, name: '/work/orchard', hash: first }, { ...row, name: '/old/orchard', hash: second }]} />);
    expect(screen.getByRole('link', { name: 'Open the map of work/orchard' })).toHaveAttribute('href', `/map/${first}`);
    expect(screen.getByRole('link', { name: 'Open the map of old/orchard' })).toHaveAttribute('href', `/map/${second}`);
  });

  it('lists a project that cannot be opened without a link, and says why', () => {
    render(<ProjectPicker destination="map" rows={[{ name: 'orchard', hash: null, sessions: 1, recordedFiles: null, totalFiles: null, lastWorkMs: null, openChanges: null }]} />);
    expect(screen.queryByRole('link')).not.toBeInTheDocument();
    expect(isInsideMaskedElement(screen.getByText('orchard'), MaskMode.Masked)).toBe(true);
    expect(isInsideMaskedElement(screen.getByText('project identity unavailable'), MaskMode.Masked)).toBe(false);
  });
});

