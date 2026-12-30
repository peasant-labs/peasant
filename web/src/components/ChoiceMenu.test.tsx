import { afterEach, describe, expect, it, vi } from 'vitest';
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react';
import { loadNamedCases } from '@/test/namedCases';
import { ChoiceMenu, type ChoiceMenuProps } from './ChoiceMenu';

interface SideCase {
  name: string;
  align: NonNullable<ChoiceMenuProps['align']>;
  windowWidth: number;
  /** Where the menu's right edge falls when it opens on the side its host asked for. */
  right: number;
  side: string;
}

const FIXTURE = 'src/components/testdata/choice_menu_side.yaml';

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe('the side a menu opens to', () => {
  it.each(loadNamedCases<SideCase>(FIXTURE))('$name', async ({ align, windowWidth, right, side }) => {
    vi.spyOn(document.documentElement, 'clientWidth', 'get').mockReturnValue(windowWidth);
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue({ right } as DOMRect);
    render(<ChoiceMenu trigger="pick" ariaLabel="picks" align={align} groups={[]} />);
    const trigger = screen.getByRole('button');
    await act(async () => { fireEvent.click(trigger); });
    expect(screen.getByRole('menu').parentElement).toHaveAttribute('data-align', side);
  });
});
