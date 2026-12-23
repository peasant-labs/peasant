import { useState } from 'react';
import { describe, expect, it } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { SearchField, SearchFieldLabels } from './SearchField';

const LABEL = 'search sessions';
const NOTE = 'a note';

function Harness() {
  const [value, setValue] = useState('');
  return <>
    <input type="checkbox" aria-label="a session" />
    <textarea aria-label={NOTE} />
    <SearchField label={LABEL} placeholder="search" value={value} onChange={setValue} />
  </>;
}

describe('the search field', () => {
  it('takes / from a ticked session, and leaves it to a text box', async () => {
    const user = userEvent.setup();
    render(<Harness />);
    await user.click(screen.getByRole('checkbox'));
    await user.keyboard('/');
    expect(screen.getByRole('searchbox', { name: LABEL })).toHaveFocus();
    await user.click(screen.getByRole('textbox', { name: NOTE }));
    await user.keyboard('/');
    expect(screen.getByRole('textbox', { name: NOTE })).toHaveValue('/');
  });

  it('keeps the focus when it is cleared', async () => {
    const user = userEvent.setup();
    render(<Harness />);
    const box = screen.getByRole('searchbox', { name: LABEL });
    await user.type(box, 'tests');
    await user.click(screen.getByRole('button', { name: SearchFieldLabels.Clear }));
    expect(box).toHaveValue('');
    expect(box).toHaveFocus();
  });
});
