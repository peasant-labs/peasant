'use client';

import { useRef } from 'react';
import { Search, X } from 'lucide-react';
import { useSlashFocus } from '@/hooks/useSlashFocus';
import './searchField.css';

export const SearchFieldLabels = Object.freeze({ Clear: 'clear search' } as const);

/** The search box above a session list. `/` moves to it, and the box says so. */
export function SearchField({ label, placeholder, value, onChange, onClear }: {
  /** The accessible name. */
  label: string;
  placeholder: string;
  value: string;
  onChange: (value: string) => void;
  /** Runs on the clear button; the default empties the box. */
  onClear?: () => void;
}) {
  const input = useRef<HTMLInputElement>(null);
  useSlashFocus(input);
  // The button leaves with the text, so the focus goes back to the box.
  const clear = () => {
    if (onClear) onClear();
    else onChange('');
    input.current?.focus();
  };
  return (
    <label className="search-field">
      <Search className="search-field-icon" aria-hidden="true" />
      <input ref={input} type="search" aria-label={label} aria-keyshortcuts="/" placeholder={placeholder} value={value} onChange={(event) => onChange(event.target.value)} />
      {value === ''
        ? <kbd className="search-field-key" aria-hidden="true">/</kbd>
        : <button type="button" className="btn btn-ghost btn-sm btn-icon search-field-clear" aria-label={SearchFieldLabels.Clear} onClick={clear}><X aria-hidden="true" /></button>}
    </label>
  );
}
