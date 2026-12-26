'use client';

import { useState, type ReactNode } from 'react';
import { ViewMenuMany } from '@/lib/ft-ui';
import { ALL_LIST_COLUMNS, ListColumn, listColumnsOf, readListColumns, writeListColumns } from '@/lib/sessions/listColumns';

/** The columns this device shows in the session lists, and the part of a view menu that changes them. */
export function useListColumns(): { columns: readonly ListColumn[]; choices: (grouped: boolean) => ReactNode } {
  const [columns, setColumns] = useState<readonly ListColumn[]>(() => readListColumns());
  // The title always shows, so it is no choice. The project is one only when nothing else on the page names it.
  const choices = (grouped: boolean) => (
    <ViewMenuMany
      label="columns"
      value={columns.map(({ wire }) => wire)}
      options={ALL_LIST_COLUMNS
        .filter((column) => column !== ListColumn.Session && !(grouped && column === ListColumn.Project))
        .map(({ wire, label }) => ({ value: wire, label }))}
      onChange={(wires) => {
        const next = listColumnsOf(wires);
        setColumns(next);
        writeListColumns(next);
      }}
    />
  );
  return { columns, choices };
}
